"use strict";

const PreviewMedia = (() => {
	const textTypes = new Set(["text/plain", "text/csv", "text/markdown", "text/tab-separated-values",
		"text/x-log", "application/json", "application/x-ndjson"]);
	const audioTypes = new Set(["audio/mp4", "audio/webm", "audio/ogg", "application/ogg", "audio/mpeg",
		"audio/flac", "audio/aac", "audio/wav", "audio/wave", "audio/x-wav"]);
	const videoTypes = new Set(["video/mp4", "video/webm", "video/ogg", "video/quicktime"]);
	const block = 256 * 1024, maximum = 2 * 1024 * 1024;
	const element = id => document.getElementById(id);

	function kind(file) {
		const type = String(file?.mime || "").split(";", 1)[0].trim().toLowerCase();
		if (textTypes.has(type)) { return "text"; }
		if (audioTypes.has(type)) { return "audio"; }
		if (videoTypes.has(type)) { return "video"; }
		return null;
	}

	function decoder(bytes) {
		let encoding = "utf-8";
		if (bytes[0] === 255 && bytes[1] === 254) { encoding = "utf-16le"; }
		if (bytes[0] === 254 && bytes[1] === 255) { encoding = "utf-16be"; }
		return new TextDecoder(encoding, { fatal: true });
	}

	function decode(reader, bytes, last) {
		let text;
		try { text = reader.decode(bytes, { stream: !last }); }
		catch { throw new PreviewDisplayError("Unsupported text encoding. Use Download to open this file."); }
		if (/[\x00-\x08\x0e-\x1f\x7f]/.test(text)) {
			throw new PreviewDisplayError("This file contains binary data. Use Download to open it.");
		}
		return text;
	}

	async function openText(view) {
		const { file, epoch, controller: { signal } } = view;
		if (!Number.isSafeInteger(file.size) || file.size < 0) { throw new PreviewDisplayError("Invalid text file size."); }
		const panel = element("text-preview"), content = element("text-content");
		const status = element("text-progress"), more = element("text-more");
		const transport = createPreviewTransport({
			file, epoch, signal, current: () => preview.active === view, limit: Number.MAX_SAFE_INTEGER,
		});
		const end = Math.min(file.size, maximum);
		let offset = 0, reader;
		view.adapter = { kind: "text" };
		signal.addEventListener("abort", () => {
			panel.hidden = true;
			more.hidden = true;
			status.textContent = content.textContent = "";
			reader = null;
		}, { once: true });

		async function load() {
			if (!canUsePreview(view) || more.disabled) { return; }
			more.disabled = true;
			status.textContent = "Loading text…";
			const stop = Math.min(end, offset + block);
			let part = "";
			while (offset < stop) {
				const next = Math.min(stop, offset + PDF_RANGE_BYTES);
				const bytes = await transport.range(offset, next);
				if (!canUsePreview(view)) { return; }
				reader ??= decoder(bytes);
				part += decode(reader, bytes, next === file.size);
				offset = next;
			}
			content.append(document.createTextNode(part));
			status.textContent = offset < end ? "Showing the first " + offset / 1024 + " KiB" :
				offset < file.size ? "Preview truncated at 2 MiB. Download for the full file." :
				file.size ? "End of file" : "Empty file";
			more.disabled = false;
			if (offset === end && document.activeElement === more) { content.focus({ preventScroll: true }); }
			more.hidden = offset === end;
			panel.hidden = false;
			element("preview-spinner").hidden = true;
			view.state = "ready";
		}
		more.disabled = false;
		more.addEventListener("click", () => load().catch(error => failPreview(view, error)), { signal });
		await load();
	}

	function revoke(path) {
		void fetch(path, {
			method: "DELETE", keepalive: true, redirect: "error", headers: { "X-Media-Revoke": "1" },
		}).catch(() => {});
	}

	async function openPlayer(view, type) {
		const { file, controller: { signal } } = view;
		const player = document.createElement(type);
		const panel = element("media-preview"), status = element("media-status");
		const check = () => { if (!canUsePreview(view)) { throw abortError(); } };
		const unavailable = () => new PreviewDisplayError("Media access ended. Reopen the file to try again.");
		let timer, path;
		view.adapter = { kind: type, player };
		signal.addEventListener("abort", () => {
			clearTimeout(timer);
			if (path) { revoke(path); }
			if (document.fullscreenElement === player) { void document.exitFullscreen().catch(() => {}); }
			player.pause();
			player.removeAttribute("src");
			player.load();
			player.remove();
			panel.hidden = true;
			status.textContent = "";
		}, { once: true });

		async function authorize() {
			const url = path || "/api/v1/files/" + encodeURIComponent(file.id) + (file.historical ? "/versions/" + encodeURIComponent(file.version_id) : "") + "/media";
			const response = await fetchWithAuth(url, {
				method: path ? "PUT" : "POST", signal, cache: "no-store", redirect: "error",
				headers: { "X-Content-SHA256": file.sha256 },
			}, check);
			if (!response.ok) { throw unavailable(); }
			const { id, ttl } = await response.json();
			if (!/^[a-f0-9-]{36}$/.test(id) || !Number.isInteger(ttl) || ttl < 1 || ttl > 60) { throw unavailable(); }
			const issued = "/api/v1/media/" + id;
			if (path && path !== issued) { throw unavailable(); }
			if (!canUsePreview(view)) { revoke(issued); return; }
			path = issued;
			timer = setTimeout(() => authorize().catch(error => failPreview(view, error)), ttl * 500);
		}

		await authorize();
		check();
		player.controls = true;
		player.preload = "metadata";
		player.playsInline = true;
		player.setAttribute("aria-label", file.name);
		const on = (event, callback) => player.addEventListener(event, () => {
			if (canUsePreview(view)) { callback(); }
		}, { signal });
		on("loadedmetadata", () => {
			view.state = "ready";
			status.textContent = "";
			updatePreviewSummary(view);
		});
		on("waiting", () => { status.textContent = "Buffering…"; });
		for (const event of ["playing", "canplay", "seeked", "pause"]) {
			on(event, () => { status.textContent = ""; });
		}
		on("error", () => {
			const unsupported = player.error?.code === 4 || player.error?.code === 3;
			failPreview(view, new PreviewDisplayError(unsupported ?
				"This browser cannot play the media format or codec. Use Download to open it." :
				"Playback interrupted. Reopen the file or use Download."));
			if (unsupported && preview.active === view) { view.state = "unsupported"; }
		});
		status.textContent = "Loading media…";
		panel.prepend(player);
		panel.hidden = false;
		element("preview-spinner").hidden = true;
		player.src = path;
	}

	return { kind, openText, openPlayer, decode, decoder };
})();
