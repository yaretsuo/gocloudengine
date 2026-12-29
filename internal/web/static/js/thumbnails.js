"use strict";

const thumbnailPrefix = 64 * 1024;
const thumbnailBytes = 32 * 1024;
const thumbnailLimit = 24;
const thumbnailRequests = 2;

function findJPEGSegment(bytes, visit) {
	if (bytes[0] !== 0xff || bytes[1] !== 0xd8) { return null; }
	const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
	let offset = 2;
	while (offset + 4 <= bytes.length && bytes[offset] === 0xff) {
		offset++;
		while (bytes[offset] === 0xff) { offset++; }
		const marker = bytes[offset++];
		if (marker === 0xda || marker === 0xd9 || offset + 2 > bytes.length) { break; }
		const length = view.getUint16(offset);
		if (length < 2 || offset + length > bytes.length) { break; }
		const match = visit(marker, view, offset + 2, offset + length);
		if (match) { return match; }
		offset += length;
	}
	return null;
}

function readEXIFThumbnail(bytes) {
	return findJPEGSegment(bytes, (marker, view, begin, end) => {
		if (marker !== 0xe1 || begin + 14 > end || view.getUint32(begin) !== 0x45786966 || view.getUint16(begin + 4) !== 0) { return null; }
		const tiff = begin + 6;
		const endian = view.getUint16(tiff);
		if (endian !== 0x4949 && endian !== 0x4d4d) { return null; }
		const little = endian === 0x4949;
		const u16 = at => view.getUint16(at, little);
		const u32 = at => view.getUint32(at, little);
		if (u16(tiff + 2) !== 42) { return null; }

		const directory = relative => {
			const at = tiff + relative;
			if (relative < 8 || at + 2 > end) { return null; }
			const count = u16(at);
			const next = at + 2 + count * 12;
			return next + 4 <= end ? { start: at + 2, next } : null;
		};
		const first = directory(u32(tiff + 4));
		const thumb = first && directory(u32(first.next));
		if (!thumb) { return null; }

		let offset = 0, length = 0;
		for (let at = thumb.start; at < thumb.next; at += 12) {
			if (u16(at + 2) !== 4 || u32(at + 4) !== 1) { continue; }
			if (u16(at) === 0x0201) { offset = u32(at + 8); }
			if (u16(at) === 0x0202) { length = u32(at + 8); }
		}
		const start = tiff + offset;
		if (offset < 8 || length < 4 || length > thumbnailBytes || start + length > end) { return null; }
		const image = bytes.subarray(start, start + length);
		if (image.at(-2) !== 0xff || image.at(-1) !== 0xd9) { return null; }
		const dimensions = findJPEGSegment(image, (tag, jpeg, from, to) => {
			if (![0xc0, 0xc1, 0xc2].includes(tag) || to - from < 6) { return null; }
			return { height: jpeg.getUint16(from + 1), width: jpeg.getUint16(from + 3) };
		});
		if (!dimensions || dimensions.width < 1 || dimensions.height < 1 ||
			dimensions.width > 256 || dimensions.height > 256) { return null; }
		return image;
	});
}

const thumbnailSourceLimit = 1024 * 1024;

function thumbnailKey(file, epoch) {
	return JSON.stringify([epoch, file.id, file.sha256, file.mime, file.size, "contain-256", 1]);
}

function thumbnailCache() {
	const entries = new Map();
	let bytes = 0;
	function remove(key) {
		const value = entries.get(key);
		if (value) { entries.delete(key); bytes -= value.size; }
	}
	return {
		get(key) {
			const value = entries.get(key);
			if (value) { entries.delete(key); entries.set(key, value); }
			return value;
		},
		put(key, blob) {
			if (!blob?.size || blob.size > 256 * 1024) { return; }
			remove(key);
			entries.set(key, blob);
			bytes += blob.size;
			while (entries.size > 48 || bytes > 3 * thumbnailSourceLimit) { remove(entries.keys().next().value); }
		},
		remove,
		hasPDF(epoch, id) {
			return [...entries.keys()].some(key => {
				const [owner, file, , mime] = JSON.parse(key);
				return epoch === owner && file === id && mime === "application/pdf";
			});
		},
		clear() { entries.clear(); bytes = 0; },
		stats: () => ({ entries: entries.size, bytes }),
	};
}

async function generateThumbnail(file, epoch, signal, reserve) {
	const { size, mime } = file;
	const jpeg = mime === "image/jpeg";
	if (!PreviewImage.supports(mime) || (!jpeg && size > thumbnailSourceLimit)) { return; }
	const transport = createPreviewTransport({
		file, epoch, signal, current: () => !signal.aborted, limit: Number.MAX_SAFE_INTEGER,
	});
	let bytes;
	if (jpeg && size > thumbnailPrefix) {
		if (!reserve(thumbnailPrefix)) { return; }
		const prefix = await transport.range(0, thumbnailPrefix);
		const embedded = readEXIFThumbnail(prefix);
		if (embedded) {
			PreviewImage.inspect(embedded, mime, true);
			return new Blob([embedded], { type: mime });
		}
		if (size > thumbnailSourceLimit || !reserve(size - thumbnailPrefix)) { return; }
		bytes = new Uint8Array(size);
		bytes.set(prefix);
		for (let i = thumbnailPrefix; i < size; i += thumbnailPrefix) {
			const end = Math.min(size, i + thumbnailPrefix);
			await transport.range(i, end, bytes.subarray(i, end));
		}
	} else {
		if (!reserve(size)) { return; }
		bytes = await transport.full();
	}
	const info = PreviewImage.inspect(bytes, mime, true);
	if (info.width * info.height * info.frames > 4 * thumbnailSourceLimit || signal.aborted) { return; }
	// ImageBitmap snapshots the default frame without starting an animation.
	const bitmap = await createImageBitmap(new Blob([bytes], { type: mime }));
	try {
		if (signal.aborted) { return; }
		const { width, height } = bitmap;
		PreviewImage.verifyDecoded(info, width, height, true);
		const scale = Math.min(1, 256 / Math.max(width, height));
		const canvas = document.createElement("canvas");
		try {
			canvas.width = Math.max(1, Math.round(width * scale));
			canvas.height = Math.max(1, Math.round(height * scale));
			canvas.getContext("2d").drawImage(bitmap, 0, 0, canvas.width, canvas.height);
			return await new Promise(resolve => canvas.toBlob(resolve, "image/webp", 0.8));
		} finally { canvas.width = canvas.height = 0; }
	} finally { bitmap.close(); }
}

function makeThumbnailObserver() {
	if (typeof IntersectionObserver !== "function") { return null; }
	const records = new Map(), visible = new Set(), jobs = new Map(), cache = thumbnailCache();
	let revision = 0, scope, observer, shown = 0, traffic = 0, encoding = false;
	// Session epochs are unique per sign-in and survive only same-session refresh.
	const owner = epoch => {
		const credentials = session.read();
		return credentials?.access && credentials.epoch === epoch;
	};
	const current = r => visible.has(r) && r.card.isConnected && owner(r.epoch) &&
		thumbnailKey(r.file, r.epoch) === r.original;

	function release(r) {
		visible.delete(r);
		r.controller?.abort();
		if (!r.url) { return; }
		r.image.onerror = null;
		r.image.removeAttribute("src");
		r.image.remove();
		r.icon.removeAttribute("hidden");
		URL.revokeObjectURL(r.url);
		r.image = r.url = null;
		shown--;
	}

	function bind(r, blob, key) {
		if (!current(r) || shown >= thumbnailLimit || r.url) { return; }
		const image = new Image();
		image.alt = "";
		image.draggable = false;
		image.decoding = "async";
		image.className = "file-thumbnail";
		r.url = URL.createObjectURL(blob);
		r.image = image;
		shown++;
		image.onerror = () => {
			if (r.image !== image) { return; }
			cache.remove(key);
			release(r);
			pump();
		};
		r.icon.setAttribute("hidden", "");
		r.icon.after(image);
		image.src = r.url;
	}

	async function run(r, controller) {
		const { signal } = controller;
		const id = r.file.id;
		try {
			let file = r.file;
			// A cached raster cannot authorize a new binding. Search and
			// starred responses also omit the digest needed for the key.
			if (!file.sha256 || cache.get(r.original)) {
				const result = await api("/api/v1/files/" + encodeURIComponent(file.id), { signal, cache: "no-store" });
				const fresh = result.data;
				if (!result.ok || fresh?.id !== file.id || fresh.mime !== file.mime || fresh.size !== file.size ||
					(file.sha256 && file.sha256 !== fresh.sha256)) { cache.remove(r.original); return; }
				file = fresh;
			}
			if (signal.aborted || !current(r) || !/^[a-f0-9]{64}$/.test(file.sha256)) { return; }
			const key = thumbnailKey(file, r.epoch);
			let blob = cache.get(key);
			if (!blob && file.mime !== "application/pdf") {
				blob = await generateThumbnail(file, r.epoch, signal, bytes => {
					if (signal.aborted || traffic + bytes > 2 * thumbnailSourceLimit) { return false; }
					traffic += bytes;
					return true;
				});
				if (!blob || signal.aborted || !current(r)) { return; }
				cache.put(key, blob);
			}
			if (blob && blob.size <= 256 * 1024 && !signal.aborted) { bind(r, blob, key); }
		} catch { /* The original icon is the fallback. */ }
		finally {
			jobs.delete(id);
			r.controller = null;
			if (!signal.aborted) { r.tried = true; }
			pump();
		}
	}

	function pump() {
		for (const r of visible) {
			if (jobs.size + Number(encoding) >= thumbnailRequests || shown + jobs.size >= thumbnailLimit) { break; }
			if (r.tried || r.url || jobs.has(r.file.id) || !current(r)) { continue; }
			if (r.file.mime === "application/pdf" && !cache.hasPDF(r.epoch, r.file.id)) { continue; }
			const controller = new AbortController();
			jobs.set(r.file.id, controller);
			r.controller = controller;
			void run(r, controller);
		}
	}

	function stop() {
		observer?.disconnect();
		observer = null;
		for (const r of visible) { release(r); }
	}

	function observe() {
		stop();
		traffic = 0;
		const next = new IntersectionObserver(entries => {
			if (observer !== next) { return; }
			// A fast scroll may cross both edges before the callback runs.
			// Release exits first and admit only the final state of each card.
			for (const { target, isIntersecting } of entries) {
				const r = records.get(target);
				if (!r || r.scope !== scope) { continue; }
				r.intersecting = isIntersecting;
				if (!isIntersecting) { release(r); }
			}
			for (const { target } of entries) {
				const r = records.get(target);
				if (visible.size === thumbnailLimit) { break; }
				if (r && r.scope === scope && r.intersecting && !visible.has(r)) {
					r.tried = false;
					visible.add(r);
				}
			}
			pump();
		});
		observer = next;
		for (const r of records.values()) {
			if (r.scope === scope) { observer.observe(r.card); }
		}
	}

	function clear(group) {
		for (const [card, r] of records) {
			if (group && r.scope !== group) { continue; }
			observer?.unobserve(card);
			release(r);
			records.delete(card);
		}
		if (!group || scope === group) { traffic = 0; }
	}
	function invalidate() {
		revision++;
		clear();
		cache.clear();
	}
	function reset() { stop(); invalidate(); }
	document.getElementById("drop-zone").addEventListener("scroll", () => { traffic = 0; }, { passive: true });

	return {
		clear, reset, invalidate,
		watch(card, file, group = "files") {
			if (!Number.isSafeInteger(file.size) || file.size <= 0 ||
				!(PreviewImage.supports(file.mime) || file.mime === "application/pdf") ||
				(file.mime !== "image/jpeg" && file.mime !== "application/pdf" && file.size > thumbnailSourceLimit)) { return; }
			const epoch = session.read()?.epoch;
			const original = thumbnailKey(file, epoch);
			const icon = card.querySelector(".file-icon svg, .catalog-icon svg");
			if (!icon || !owner(epoch)) { return; }
			records.set(card, { card, file, scope: group, icon, epoch, original });
			if (scope === group) { observer?.observe(card); }
		},
		setLayout() { observe(); },
		setVisible(value) { scope = value; observe(); },
		rememberPDF(file, epoch, signal, canvas) {
			if (file?.historical) { return; }
			if (!file || signal.aborted || encoding || jobs.size >= thumbnailRequests || !owner(epoch) || !file.sha256 ||
				!canvas.width || !canvas.height || Math.max(canvas.width, canvas.height) > 256) { return; }
			const key = thumbnailKey(file, epoch);
			if (cache.get(key)) { return; }
			const generation = revision;
			encoding = true;
			try {
				canvas.toBlob(blob => {
					encoding = false;
					if (blob && generation === revision && !signal.aborted && owner(epoch)) {
						cache.put(key, blob);
						for (const r of records.values()) {
							if (r.file.id === file.id && r.epoch === epoch) { r.tried = false; }
						}
					}
					pump();
				}, "image/png");
			} catch { encoding = false; }
		},
		stats: () => ({ ...cache.stats(), shown, jobs: jobs.size + Number(encoding), queued: visible.size, traffic }),
	};
}
