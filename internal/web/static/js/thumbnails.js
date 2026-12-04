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

function makeThumbnailObserver() {
	if (typeof IntersectionObserver !== "function") { return null; }
	const records = new Map(), waiting = new Set(), cache = new Map();
	let shown = 0, running = 0, visible = true, grid = true;

	function clearImage(record) {
		if (!record.url) { return; }
		URL.revokeObjectURL(record.url);
		record.url = null;
		record.image.remove();
		record.icon.hidden = false;
		shown--;
	}

	function showImage(record, blob) {
		const image = new Image();
		image.alt = "";
		image.decoding = "async";
		image.className = "file-thumbnail";
		record.url = URL.createObjectURL(blob);
		record.image = image;
		record.icon.hidden = true;
		record.icon.after(image);
		image.src = record.url;
		shown++;
		image.onerror = () => {
			if (record.image !== image || !record.url) { return; }
			record.unavailable = true;
			cache.delete(record.card);
			clearImage(record);
			pump();
		};
	}

	async function readThumbnail(record) {
		const controller = new AbortController();
		record.controller = controller;
		activeTransfers.add(controller);
		running++;
		try {
			const bytes = await readFileRange(record.file, 0, thumbnailPrefix, controller.signal, session.read()?.epoch);
			const jpeg = readEXIFThumbnail(bytes);
			if (!jpeg) { record.unavailable = true; return; }
			const blob = new Blob([jpeg], { type: "image/jpeg" });
			if (!controller.signal.aborted && record.intersecting && record.card.isConnected) {
				cache.set(record.card, blob);
				if (cache.size > thumbnailLimit) { cache.delete(cache.keys().next().value); }
				showImage(record, blob);
			}
		} catch {
			if (!controller.signal.aborted) { record.unavailable = true; }
		} finally {
			running--;
			activeTransfers.delete(controller);
			record.controller = null;
			if (controller.signal.aborted && record.intersecting && records.has(record.card)) { waiting.add(record); }
			pump();
		}
	}

	function pump() {
		while (visible && grid && running < thumbnailRequests && shown + running < thumbnailLimit && waiting.size) {
			const record = waiting.values().next().value;
			waiting.delete(record);
			if (record.unavailable || !record.intersecting || record.url || record.controller || !record.card.isConnected) { continue; }
			const cached = cache.get(record.card);
			if (cached) { showImage(record, cached); }
			else { void readThumbnail(record); }
		}
	}

	const observer = new IntersectionObserver(entries => {
		for (const { target, isIntersecting } of entries) {
			const record = records.get(target);
			if (!record || !visible || !grid) { continue; }
			record.intersecting = isIntersecting;
			if (isIntersecting) { waiting.add(record); }
			else {
				waiting.delete(record);
				record.controller?.abort();
				clearImage(record);
			}
		}
		pump();
	});

	function stop() {
		observer.disconnect();
		waiting.clear();
		for (const record of records.values()) {
			record.intersecting = false;
			record.controller?.abort();
			clearImage(record);
		}
	}

	function update() {
		if (visible && grid) {
			for (const card of records.keys()) { observer.observe(card); }
		} else { stop(); }
	}

	function clear() {
		stop();
		records.clear();
		cache.clear();
	}

	window.addEventListener("pagehide", clear);
	return {
		clear,
		watch(card, file) {
			if (file.mime?.toLowerCase() !== "image/jpeg" || !Number.isSafeInteger(file.size) || file.size <= thumbnailPrefix) { return; }
			records.set(card, { card, file, icon: card.querySelector(".file-icon svg") });
			if (visible && grid) { observer.observe(card); }
		},
		setLayout(value) {
			if (grid !== value) { grid = value; update(); }
		},
		setVisible(value) {
			if (visible !== value) { visible = value; update(); }
		},
	};
}
