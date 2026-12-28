"use strict";

(() => {
	const nativeFetch = window.fetch.bind(window);
	const pdfBytes = nativeFetch("/fixture.pdf").then(response => response.arrayBuffer());
	const png = Uint8Array.from(atob("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="), c => c.charCodeAt(0));
	const items = ["a.png", "b.pdf", "c.png", "info.bin"].map((name, i) => ({
		id: "00000000-0000-4000-8000-00000000000" + (i + 1), name, folder_id: null,
		mime: ["image/png", "application/pdf", "image/png", "application/octet-stream"][i],
		size: png.length, sha256: String(i).repeat(64), created_at: "2026-01-01T00:00:00Z",
	}));
	const [a, b, c, info] = items;
	for (let i = 0; i < 40; i++) {
		items.push({ ...info, id: crypto.randomUUID(), name: "scroll-" + i + ".txt" });
	}
	const byId = id => document.getElementById(id);
	const path = file => "/files/" + file.id;
	const delay = ms => new Promise(resolve => setTimeout(resolve, ms));
	const assert = (condition, message) => { if (!condition) { throw new Error(message); } };
	const errors = [];
	window.addEventListener("error", event => errors.push(event.message));
	window.addEventListener("unhandledrejection", event => errors.push(String(event.reason)));
	window.addEventListener("securitypolicyviolation", event => errors.push(event.violatedDirective));
	async function until(test, label) {
		const end = performance.now() + 8000;
		while (!test()) {
			assert(performance.now() < end, label + " " + byId("preview-error").textContent);
			await delay(10);
		}
	}

	// Use the application's own bootstrap migration in a fresh browser profile.
	localStorage.setItem("gce.session.epoch", "fixture");
	localStorage.setItem("gce.session.v2", JSON.stringify({ epoch: "fixture", access: "synthetic", refresh: "fixture", status: "ready" }));
	let hold, ranges = 0, content = 0, stale = 0;
	// Mark only the catalog's own signals in this synthetic network. The
	// foreground preview must still satisfy the strict active-file checks.
	const thumbnailSignals = new WeakSet();
	const generate = generateThumbnail, send = fetchWithAuth;
	generateThumbnail = (file, epoch, signal, reserve) => {
		thumbnailSignals.add(signal);
		return generate(file, epoch, signal, reserve);
	};
	fetchWithAuth = (input, options, check) => {
		if (thumbnailSignals.has(options.signal) || (options.cache === "no-store" && !check && /^\/api\/v1\/files\/[^/]+$/.test(input))) {
			const headers = new Headers(options.headers);
			headers.set("X-Fixture-Thumbnail", "1");
			return send(input, { ...options, headers }, check);
		}
		return send(input, options, check);
	};
	window.fetch = async request => {
		const url = new URL(request.url || request, location.origin);
		if (!url.pathname.startsWith("/api/v1/")) { return nativeFetch(request); }
		assert(request.headers.get("Authorization") === "Bearer synthetic", "auth missing");
		const endpoint = url.pathname.slice("/api/v1".length);
		if (endpoint === "/me") { return Response.json({ email: "fixture@example.invalid" }); }
		if (endpoint === "/folders") { return Response.json({ items: [] }); }
		if (endpoint === "/files") { return Response.json({ items }); }
		const file = items.find(item => path(item) === endpoint || path(item) + "/content" === endpoint);
		assert(file, "unexpected API request");
		if (request.headers.has("X-Fixture-Thumbnail")) {
			if (!session.read()?.access || request.signal.aborted || !document.querySelector('[data-id="' + file.id + '"]')) { stale++; }
			if (endpoint === path(file)) { return Response.json(file); }
			assert(file === a || file === c, "unexpected thumbnail content");
			content++;
			return new Response(png, { headers: { "Content-Type": file.mime, "X-Content-SHA256": file.sha256 } });
		}
		if (!preview.active || preview.active.id !== file.id || request.signal.aborted) { stale++; }
		if (file === b) { b.size = (await pdfBytes).byteLength; }
		if (endpoint === path(file)) {
			if (hold) {
				const gate = hold;
				hold = null;
				gate.signal = request.signal;
				await gate.promise; // deliberately disregard abort
			}
			return Response.json(file);
		}
		content++;
		const headers = { "Content-Type": file.mime, "X-Content-SHA256": file.sha256 };
		if (file !== b) { return new Response(png, { headers }); }
		ranges++;
		assert(request.headers.get("Range") === "bytes=0-" + (b.size - 1), "PDF Range");
		return new Response(await pdfBytes, { status: 206, headers: { ...headers, "Content-Range": "bytes 0-" + (b.size - 1) + "/" + b.size } });
	};

	const urls = new Set(), thumbnails = new Set();
	let issued = 0, revoked = 0, documents = 0, peak = 0, created = 0, destroyed = 0;
	const create = URL.createObjectURL, revoke = URL.revokeObjectURL;
	URL.createObjectURL = blob => {
		const url = create(blob);
		if (blob.type === "image/webp" || (blob.type === "image/png" && blob.size !== png.length)) { thumbnails.add(url); }
		else if (blob.type === "image/png") {
			assert(!urls.size, "overlapping image URLs");
			issued++;
			urls.add(url);
		}
		return url;
	};
	URL.revokeObjectURL = url => {
		thumbnails.delete(url);
		if (urls.delete(url)) { revoked++; }
		revoke(url);
	};
	const load = getPDFJS;
	getPDFJS = async signal => {
		const lib = await load(signal);
		assert(lib.version === "6.5.438", "vendor version");
		return { ...lib, getDocument(options) {
			const task = lib.getDocument(options);
			created++;
			peak = Math.max(peak, ++documents);
			const destroy = task.destroy.bind(task);
			task.destroy = async () => {
				await destroy();
				await delay(10);
				documents--;
				destroyed++;
			};
			return task;
		} };
	};

	async function ready(file) {
		await until(() => preview.active?.id === file.id && preview.active.state === "ready", file.name);
		assert(byId("preview-file-name").textContent === file.name && preview.active.sha256 === file.sha256, "stale metadata");
		assert(byId("preview-modal").open && document.querySelectorAll("dialog[open]").length === 1, "dialog count");
		assert(Object.isFrozen(preview.active.file), "mutable snapshot");
		if (file === b) {
			assert(byId("preview-image").hidden && !urls.size && documents === 1, "PDF ownership");
		} else {
			assert(!byId("preview-image").hidden && urls.size === 1 && !documents, "image ownership");
		}
	}
	async function workspace() {
		await until(() => location.pathname === "/files" && !preview.active && !!renderedEntry, "workspace");
		assert(!byId("preview-modal").open && !urls.size && !byId("pdf-canvas").width, "incomplete close");
	}
	async function run() {
		await ready(a); // cold direct route
		byId("preview-close").click();
		await workspace();
		const selector = '#file-list [data-id="' + a.id + '"] .card-open';
		await until(() => document.querySelector(selector), "directory entry");
		const trigger = document.querySelector(selector);
		trigger.focus();
		trigger.dispatchEvent(new MouseEvent("click", { bubbles: true, detail: 1 }));
		assert(selectedEntries.size === 1, "selection");
		const selection = [...selectedEntries.keys()].join();
		const workspaceScroll = byId("drop-zone");
		workspaceScroll.scrollTop = 42;
		const offset = workspaceScroll.scrollTop;
		assert(offset > 0, "scroll fixture");
		const gate = hold = Promise.withResolvers();
		trigger.click();
		await until(() => gate.signal, "metadata request");
		document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "Delete", bubbles: true }));
		assert(document.querySelectorAll("dialog[open]").length === 1, "shortcut escaped");
		history.back();
		await workspace();
		assert(gate.signal.aborted && document.activeElement === trigger, "metadata cancellation/focus");
		history.forward();
		await ready(a);
		const historySize = history.length;
		await navigateTo(path(b));
		await ready(b);
		const current = preview.active;
		gate.resolve();
		await delay(25);
		assert(current === preview.active && byId("preview-file-name").textContent === b.name, "late metadata");
		const canvas = byId("pdf-canvas");
		const center = () => canvas.getContext("2d").getImageData(canvas.width / 2, canvas.height / 2, 1, 1).data;
		assert(center()[0] === 255 && center()[2] === 0, "red first page");
		const width = canvas.width;
		await changePDFZoom(1.2);
		assert(canvas.width > width, "PDF zoom");
		await goToPDFPage(1);
		assert(center()[2] === 255 && center()[0] === 0, "blue second page");
		await navigateTo(path(info));
		assert(preview.active.state === "unsupported" && !byId("preview-details").hidden, "information fallback");
		for (let i = 0; i < 2; i++) {
			byId("preview-modal").dispatchEvent(new Event("cancel", { cancelable: true }));
		}
		await workspace();
		assert(document.activeElement === trigger && [...selectedEntries.keys()].join() === selection, "selection/focus lost");

		assert(workspaceScroll.scrollTop === offset, "workspace scrolled");
		const pending = navigateTo(path(b));
		const opening = preview.active;
		dismissPreview();
		await pending;
		await workspace();
		assert(opening.state === "closed" && opening.controller.signal.aborted, "immediate dismissal");
		const iterations = 20;
		for (let i = 0; i < iterations; i++) {
			await Promise.all([navigateTo(path(a)), navigateTo(path(b)), navigateTo(path(c))]);
			await ready(c);
			await navigateTo(path(b));
			await ready(b);
			await navigateTo(path(a));
			await ready(a);
			await navigateTo(path(a));
			assert(history.length === historySize, "extra history entry");
			dismissPreview();
			await workspace();
			assert(!documents && !byId("preview-meta").textContent, "late cleanup");
		}
		await navigateTo(path(a));
		await ready(a);
		const last = preview.active;
		const logout = session.logout;
		let loggedOut = false;
		session.logout = async expected => {
			await logout(expected);
			loggedOut = true;
			await new Promise(() => {}); // keep the test document for the final assertions
		};
		byId("sign-out").click();
		await until(() => loggedOut, "logout");
		const count = content;
		await delay(100);
		assert(!session.read() && !preview.active && last.controller.signal.aborted, "logout cleanup");
		assert(!thumbnails.size && !thumbnailObserver.stats().entries && !thumbnailObserver.stats().jobs, "thumbnail leak");
		assert(content === count && !stale && !urls.size && issued === revoked, "stale request or URL leak");
		assert(peak === 1 && created === destroyed && !documents && ranges >= iterations, "document overlap");
		assert(!errors.length, errors.join(", "));
		return { ok: true, iterations, issued, revoked, created, destroyed, peak, ranges, stale };
	}
	run().catch(error => ({ ok: false, error: String(error), stack: error.stack, errors }))
		.then(result => nativeFetch("/result", { method: "POST", body: JSON.stringify(result) }));
})();
