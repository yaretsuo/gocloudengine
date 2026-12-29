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

const thumbnailMiB = 1024 * 1024;
const thumbnailSourceLimit = 4 * thumbnailMiB;
const thumbnailBurst = 2 * thumbnailMiB;
const thumbnailSourceCap = mime => ["image/png", "image/jpeg"].includes(mime) ? thumbnailSourceLimit : thumbnailMiB;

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
			while (entries.size > 48 || bytes > 3 * thumbnailMiB) { remove(entries.keys().next().value); }
		},
		remove,
		clear() { entries.clear(); bytes = 0; },
		stats: () => ({ entries: entries.size, bytes }),
	};
}

async function generateThumbnail(file, epoch, signal, reserve) {
	const { size, mime } = file;
	const jpeg = mime === "image/jpeg";
	if (!PreviewImage.supports(mime) || (!jpeg && size > thumbnailSourceCap(mime))) { return; }
	const transport = createPreviewTransport({
		file, epoch, signal, current: () => !signal.aborted, limit: Number.MAX_SAFE_INTEGER,
	});
	let bytes;
	if (jpeg && size > thumbnailPrefix) {
		if (!reserve(size > thumbnailSourceLimit ? thumbnailPrefix : size)) { return; }
		const prefix = await transport.range(0, thumbnailPrefix);
		const embedded = readEXIFThumbnail(prefix);
		if (embedded) {
			try {
				PreviewImage.inspect(embedded, mime, true);
				return new Blob([embedded], { type: mime });
			} catch { /* The full JPEG may still have a valid primary image. */ }
		}
		if (size > thumbnailSourceLimit) { return; }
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
	if (info.width * info.height * info.frames > 4 * thumbnailMiB || signal.aborted) { return; }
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

// Cold covers share the viewer worker slot. A visible document always
// preempts the cover, including a pending range read or password prompt.
async function generatePDFCover(file, epoch, parent) {
	const controller = new AbortController();
	const signal = AbortSignal.any([parent, controller.signal, AbortSignal.timeout(8000)]);
	const current = () => !signal.aborted && !preview.active && !preview.retiring && session.read()?.epoch === epoch;
	const transport = createPreviewTransport({ file, epoch, signal, current, limit: PDF_PREVIEW_BYTES });
	const pdfjs = await awaitAbortable(getPDFJS(signal), signal);
	const first = await transport.range(0, Math.min(file.size, PDF_RANGE_BYTES));
	if (!current()) { return; }
	const canvas = document.createElement("canvas");
	canvas.width = canvas.height = 0;
	const pdf = new PDFViewer.Surfaces(canvas, true);
	pdf.signal = signal;
	pdf.current = current;
	pdf.coverBytesLeft = thumbnailMiB - first.length;
	const cancel = () => controller.abort();
	const task = createPDFTask(pdf, file, pdfjs, first, transport, cancel);
	task.onPassword = cancel;
	let closing;
	const close = () => { closing ??= destroyPDFTask(task); };
	signal.addEventListener("abort", close, { once: true });
	try {
		const doc = await awaitAbortable(task.promise, signal);
		const page = await awaitAbortable(doc.getPage(1), signal);
		checkAbort(signal);
		const base = page.getViewport({ scale: 1 });
		const viewport = page.getViewport({ scale: 168 / Math.max(base.width, base.height) });
		await pdf.paint(page, canvas, viewport, signal, true);
		if (!current()) { return; }
		return await new Promise(resolve => canvas.toBlob(resolve, "image/png"));
	} finally {
		close();
		controller.abort();
		pdf.clearScratch();
		canvas.width = canvas.height = 0;
		await closing;
	}
}

function makeThumbnailObserver() {
	if (typeof IntersectionObserver !== "function") { return null; }
	const records = new Map(), visible = new Set(), jobs = new Map(), cache = thumbnailCache();
	let revision = 0, scope, observer, shown = 0, traffic = 0, encoding = false;
	let suspended = false, cover = false, refill, available = thumbnailBurst;

	// Give visible files another turn without requiring a scroll. Admission
	// charges the whole source before a read, even if the request is aborted.
	function canRead(r, bytes) {
		if (bytes > available) {
			r.deferred = bytes;
			refill ??= setTimeout(() => {
				refill = null;
				available = Math.min(thumbnailSourceLimit, available + thumbnailBurst);
				for (const item of visible) {
					if (item.deferred) { item.tried = false; }
				}
				pump();
			}, 1000);
			return false;
		}
		r.deferred = 0;
		return true;
	}

	function reserve(r, bytes) {
		if (r.controller.signal.aborted || !canRead(r, bytes)) { return false; }
		available -= bytes;
		traffic += bytes;
		return true;
	}

	function resetTraffic() {
		if (refill) { clearTimeout(refill); refill = null; }
		traffic = 0;
		available = thumbnailBurst;
	}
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
		const isPDF = r.file.mime === "application/pdf";
		if (isPDF) { cover = true; }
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
			if (!blob) {
				if (isPDF) {
					if (preview.retiring) { await waitForPDFRelease(signal); }
					if (!reserve(r, Math.min(thumbnailMiB, file.size))) { return; }
					blob = await generatePDFCover(file, r.epoch, signal);
				} else {
					blob = await generateThumbnail(file, r.epoch, signal, bytes => reserve(r, bytes));
				}
				if (!blob || signal.aborted || !current(r)) { return; }
				cache.put(key, blob);
			}
			if (blob && blob.size <= 256 * 1024 && !signal.aborted) { bind(r, blob, key); }
		} catch { /* The original icon is the fallback. */ }
		finally {
			if (isPDF) { cover = false; }
			jobs.delete(id);
			r.controller = null;
			if (!signal.aborted) { r.tried = true; }
			pump();
		}
	}

	function pump() {
		if (suspended) { return; }
		for (const r of visible) {
			if (jobs.size + Number(encoding) >= thumbnailRequests || shown + jobs.size >= thumbnailLimit) { break; }
			if (r.tried || r.url || jobs.has(r.file.id) || !current(r)) { continue; }
			if (r.file.mime === "application/pdf" && cover) { continue; }
			// Don't re-fetch search metadata on every refill while waiting.
			if (r.deferred && !canRead(r, r.deferred)) { continue; }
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
		resetTraffic();
		if (suspended) { return; }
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
					r.deferred = 0;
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
		if (!group || scope === group) { resetTraffic(); }
	}
	function invalidate() {
		revision++;
		clear();
		cache.clear();
	}
	function reset() { suspended = false; stop(); invalidate(); }

	return {
		clear, reset, invalidate,
		suspend() { suspended = true; stop(); resetTraffic(); },
		resume() { suspended = false; observe(); },
		watch(card, file, group = "files") {
			if (!Number.isSafeInteger(file.size) || file.size <= 0 ||
				(file.mime === "application/pdf" && file.size > PDF_PREVIEW_BYTES) ||
				!(PreviewImage.supports(file.mime) || file.mime === "application/pdf") ||
				(file.mime !== "image/jpeg" && file.mime !== "application/pdf" && file.size > thumbnailSourceCap(file.mime))) { return; }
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
				!canvas.width || !canvas.height) { return; }
			const key = thumbnailKey(file, epoch);
			if (cache.get(key)) { return; }
			const generation = revision;
			encoding = true;
			let small;
			try {
				const scale = 256 / Math.max(canvas.width, canvas.height);
				if (scale < 1) {
					small = document.createElement("canvas");
					small.width = Math.max(1, Math.floor(canvas.width * scale));
					small.height = Math.max(1, Math.floor(canvas.height * scale));
					small.getContext("2d").drawImage(canvas, 0, 0, small.width, small.height);
				}
				(small || canvas).toBlob(blob => {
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
			finally { if (small) { small.width = small.height = 0; } }
		},
		stats: () => ({ ...cache.stats(), shown, jobs: jobs.size + Number(encoding), queued: visible.size, traffic }),
	};
}
