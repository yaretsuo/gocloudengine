"use strict";

// Inspect container structure only. No DOM, decompression or retained input.
// Count headers separately from opaque payloads skipped by validated lengths.
const PreviewImage = (() => {
	const KiB = 1024, MiB = KiB * KiB;
	const maxBytes = 16 * MiB, maxHeaders = 256 * KiB;
	const types = new Set(["image/jpeg", "image/png", "image/gif", "image/webp"]);
	const messages = {
		format: "This image format is not supported. Use Download instead.",
		mismatch: "The image format does not match its file type.",
		invalid: "This image is invalid or incomplete.",
		size: "This image is too large to preview. Use Download instead.",
		headers: "This image is too complex to preview. Use Download instead.",
		pixels: "Image dimensions exceed the preview limits. Use Download instead.",
		animation: "This animation exceeds the preview limits. Use Download instead.",
		dimensions: "The decoded image dimensions do not match the file.",
	};
	class Failure extends Error {
		constructor(code) {
			super(messages[code]);
			this.code = code;
		}
	}
	function requireValid(ok, code = "invalid") {
		if (!ok) { throw new Failure(code); }
	}

	function dimensions(width, height, constrained) {
		requireValid(Number.isSafeInteger(width) && width > 0 && Number.isSafeInteger(height) && height > 0);
		const pixels = (constrained ? 8 : 16) * MiB;
		requireValid(width <= 16384 && height <= 16384 && width <= pixels / height, "pixels");
	}

	function verifyDecoded(info, width, height, constrained) {
		dimensions(width, height, constrained);
		requireValid((width === info.width && height === info.height) ||
			(info.swapped && width === info.height && height === info.width), "dimensions");
	}

	class Reader {
		constructor(bytes, constrained) {
			this.bytes = bytes;
			this.view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
			this.end = bytes.length;
			this.constrained = constrained;
			this.pos = this.inspected = this.frames = 0;
			this.swapped = this.hasExif = false;
		}

		// All lengths come from unsigned fields of at most 32 bits.
		take(n, end = this.end, payload = false) {
			requireValid(n >= 0 && n <= end - this.pos);
			if (!payload) {
				requireValid(n <= maxHeaders - this.inspected, "headers");
				this.inspected += n;
			}
			const start = this.pos;
			this.pos += n;
			return start;
		}

		tag(at) {
			const v = this.view;
			return String.fromCharCode(v.getUint8(at), v.getUint8(at + 1), v.getUint8(at + 2), v.getUint8(at + 3));
		}

		canvas(width, height) {
			requireValid(this.pos <= maxHeaders, "headers");
			dimensions(width, height, this.constrained);
			this.width = width;
			this.height = height;
		}

		frame(x, y, w, h, animated) {
			requireValid(w > 0 && h > 0 && w <= this.width - x && h <= this.height - y);
			this.frames++;
			// Charge the whole compositing surface even for tiny delta frames.
			if (animated || this.frames > 1) {
				requireValid(this.end <= 8 * MiB && this.frames <= 128 &&
					this.frames <= 64 * MiB / (this.width * this.height), "animation");
			}
		}

		// Only the primary TIFF orientation may authorize transposed dimensions.
		// Opaque or malformed optional metadata never grants that exception.
		exif(start, end) {
			requireValid(!this.hasExif);
			this.hasExif = true;
			const v = this.view;
			if (end - start >= 6 && this.tag(start) === "Exif" && !v.getUint16(start + 4)) { start += 6; }
			if (end - start < 8) { return; }
			const little = v.getUint16(start) === 0x4949;
			if ((!little && v.getUint16(start) !== 0x4d4d) || v.getUint16(start + 2, little) !== 42) { return; }
			const dir = start + v.getUint32(start + 4, little);
			if (dir < start + 8 || dir + 2 > end) { return; }
			const count = v.getUint16(dir, little);
			if (dir + 2 + count * 12 + 4 > end) { return; }
			let orientation = false;
			for (let i = 0; i < count; i++) {
				const at = dir + 2 + i * 12;
				if (v.getUint16(at, little) !== 274) { continue; }
				requireValid(!orientation);
				orientation = true;
				const value = v.getUint16(at + 8, little);
				this.swapped = v.getUint16(at + 2, little) === 3 && v.getUint32(at + 4, little) === 1 &&
					value >= 5 && value <= 8;
			}
		}

		jpeg() {
			const v = this.view;
			requireValid(v.getUint16(this.take(2)) === 0xffd8, "mismatch");
			const components = new Set();
			let scanning = false, entropy = false, interval = 0, restart = 0;
			for (;;) {
				if (scanning) {
					// JPEG scans have no length. Search disjoint payload spans once
					// (encoded cap); charge all marker, fill and escape bytes.
					const next = this.bytes.indexOf(0xff, this.pos);
					requireValid(next >= this.pos);
					if (next > this.pos) {
						this.take(next - this.pos, this.end, true);
						entropy = true;
					}
				}
				requireValid(v.getUint8(this.take(1)) === 0xff);
				let marker = v.getUint8(this.take(1));
				if (scanning && marker === 0) {
					entropy = true; // Stuffed FF.
					continue;
				}
				while (marker === 0xff) { marker = v.getUint8(this.take(1)); }
				if (scanning) {
					requireValid(entropy);
					entropy = false;
					if (marker >= 0xd0 && marker <= 0xd7) {
						requireValid(interval && marker === 0xd0 + restart);
						restart = (restart + 1) % 8;
						continue;
					}
					if (marker === 0xd9) {
						requireValid(this.pos === this.end);
						return;
					}
					scanning = false;
				}
				requireValid(marker >= 0xc0 && !(marker >= 0xd0 && marker <= 0xd9));
				const len = v.getUint16(this.take(2));
				requireValid(len >= 2);
				const at = this.take(len - 2);
				if ([0xc0, 0xc1, 0xc2].includes(marker)) {
					requireValid(!components.size && len >= 8 && v.getUint8(at) === 8);
					const count = v.getUint8(at + 5);
					requireValid([1, 3, 4].includes(count) && len === 8 + 3 * count);
					for (let i = 0; i < count; i++) { components.add(v.getUint8(at + 6 + 3 * i)); }
					requireValid(components.size === count);
					this.canvas(v.getUint16(at + 3), v.getUint16(at + 1));
				} else if (marker === 0xda) {
					requireValid(len >= 6);
					const scans = v.getUint8(at);
					requireValid(scans && scans <= components.size && len === 6 + 2 * scans);
					const available = new Set(components);
					for (let i = 0; i < scans; i++) { requireValid(available.delete(v.getUint8(at + 1 + 2 * i))); }
					scanning = true;
					restart = 0;
				} else if (marker === 0xdd) {
					requireValid(len === 4);
					interval = v.getUint16(at);
				} else if (marker === 0xe1 && len >= 8 && this.tag(at) === "Exif" && !v.getUint16(at + 4)) {
					this.exif(at, this.pos);
				} else {
					// No deferred height (DNL), hierarchical or unsupported SOF.
					requireValid([0xc4, 0xcc, 0xdb, 0xfe].includes(marker) || (marker >= 0xe0 && marker <= 0xef));
				}
			}
		}

		gif() {
			const v = this.view;
			const at = this.take(6);
			requireValid(this.tag(at) === "GIF8" && [0x3761, 0x3961].includes(v.getUint16(4)), "mismatch");
			this.take(7);
			this.canvas(v.getUint16(6, true), v.getUint16(8, true));
			const palette = flags => {
				if (flags & 128) { this.take(6 << (flags & 7), this.end, true); }
			};
			const global = v.getUint8(10);
			palette(global);
			let pendingControl = false;
			for (;;) {
				const introducer = v.getUint8(this.take(1));
				if (introducer === 0x3b) {
					requireValid(this.frames && !pendingControl && this.pos === this.end);
					return;
				}
				if (introducer === 0x2c) {
					pendingControl = false;
					const p = this.take(9);
					this.frame(v.getUint16(p, true), v.getUint16(p + 2, true),
						v.getUint16(p + 4, true), v.getUint16(p + 6, true), false);
					const flags = v.getUint8(p + 8);
					requireValid(!(flags & 0x18) && ((flags | global) & 128));
					palette(flags);
					const bits = v.getUint8(this.take(1));
					requireValid(bits >= 2 && bits <= 8);
				} else {
					requireValid(introducer === 0x21);
					const label = v.getUint8(this.take(1));
					if (label === 0xf9) {
						const p = this.take(6);
						requireValid(!pendingControl && v.getUint8(p) === 4 && v.getUint8(p + 5) === 0);
						requireValid(v.getUint8(p + 1) < 16); // No reserved bits or disposal methods 4–7.
						pendingControl = true;
						continue;
					}
					requireValid(label === 0xff || label === 0xfe);
					if (label === 0xff) {
						requireValid(v.getUint8(this.take(1)) === 11);
						this.take(11);
					}
				}
				let size = v.getUint8(this.take(1));
				requireValid(introducer !== 0x2c || size > 0);
				while (size) {
					this.take(size, this.end, true);
					size = v.getUint8(this.take(1));
				}
			}
		}

		png() {
			const v = this.view;
			this.take(8);
			requireValid(v.getUint32(0) === 0x89504e47 && v.getUint32(4) === 0x0d0a1a0a, "mismatch");
			let count = 0, sequence = 0, controls = 0;
			let color, depth, palette = false;
			let idat = false, data = false, closed = false, frameData = false;
			while (this.pos < this.end) {
				const chunk = this.take(8), length = v.getUint32(chunk), type = this.tag(chunk + 4);
				const header = ["IHDR", "acTL", "fcTL", "eXIf"].includes(type);
				const p = this.pos;
				if (type === "fdAT") {
					requireValid(frameData && length > 4);
					this.take(4); // Sequence number, followed by compressed data.
					this.take(length - 4, this.end, true);
				} else {
					this.take(length, this.end, !header);
				}
				this.take(4); // CRC belongs to the decoder.
				if (chunk === 8) {
					requireValid(type === "IHDR" && length === 13);
					this.canvas(v.getUint32(p), v.getUint32(p + 4));
					const depths = { 0: [1, 2, 4, 8, 16], 2: [8, 16], 3: [1, 2, 4, 8], 4: [8, 16], 6: [8, 16] };
					color = v.getUint8(p + 9);
					depth = v.getUint8(p + 8);
					requireValid(depths[color]?.includes(depth) &&
						!v.getUint16(p + 10) && v.getUint8(p + 12) <= 1);
					continue;
				}
				if (idat && type !== "IDAT") { closed = true; }
				switch (type) {
				case "PLTE":
					requireValid(!palette && !idat && color !== 0 && color !== 4 &&
						length > 0 && length % 3 === 0 && length <= 3 * (color === 3 ? 2 ** depth : 256));
					palette = true;
					break;
				case "acTL":
					requireValid(!idat && !count && length === 8);
					count = v.getUint32(p);
					requireValid(count > 0);
					requireValid(count <= 128 && this.end <= 8 * MiB, "animation");
					break;
				case "fcTL": {
					requireValid(count && length === 26 && v.getUint32(p) === sequence++);
					if (controls || idat) { requireValid(data); }
					const w = v.getUint32(p + 4), h = v.getUint32(p + 8);
					requireValid((idat || (w === this.width && h === this.height)) &&
						v.getUint8(p + 24) <= 2 && v.getUint8(p + 25) <= 1);
					this.frame(v.getUint32(p + 12), v.getUint32(p + 16), w, h, true);
					controls++;
					// Only a frame started after the default image can use fdAT.
					frameData = idat;
					data = false;
					break;
				}
				case "IDAT":
					requireValid(!closed && (color !== 3 || palette));
					// The fallback image may be distinct from all animation frames.
					if (!idat && !controls) { this.frame(0, 0, this.width, this.height, !!count); }
					idat = true;
					data ||= length > 0;
					break;
				case "fdAT":
					requireValid(v.getUint32(p) === sequence++);
					data = true;
					break;
				case "IEND":
					requireValid(idat && data && count === controls && !length && this.pos === this.end);
					return;
				case "eXIf":
					this.exif(p, p + length);
					break;
				default:
					requireValid(/^[a-z][A-Za-z]{3}$/.test(type));
				}
			}
			throw new Failure("invalid");
		}

		u24(at) {
			return this.view.getUint16(at, true) + 65536 * this.view.getUint8(at + 2);
		}

		// A frame must contain exactly one matching, independently sized bitstream.
		webpChunks(end, frame) {
			const v = this.view;
			let alpha = false, image = false, animated = false, anim = false;
			while (this.pos < end) {
				const start = this.take(8, end), type = this.tag(start);
				const length = v.getUint32(start + 4, true), stop = this.pos + length;
				requireValid(stop + (length & 1) <= end);
				if (type === "VP8X") {
					requireValid(start === 12 && length === 10);
					const p = this.take(10, stop);
					requireValid(!(v.getUint8(p) & 0xc1) && !this.u24(p + 1));
					animated = !!(v.getUint8(p) & 2);
					this.canvas(this.u24(p + 4) + 1, this.u24(p + 7) + 1);
				} else if (type === "ANIM") {
					requireValid(animated && !anim && length === 6);
					this.take(6, stop);
					anim = true;
				} else if (type === "ANMF") {
					requireValid(anim);
					const p = this.take(16, stop);
					const width = this.u24(p + 6) + 1, height = this.u24(p + 9) + 1;
					requireValid(!(v.getUint8(p + 15) & 0xfc));
					this.frame(this.u24(p) * 2, this.u24(p + 3) * 2, width, height, true);
					this.webpChunks(stop, { width, height });
				} else if (type === "ALPH") {
					requireValid(this.width && !animated && !alpha && !image && length > 1);
					const flags = v.getUint8(this.take(1, stop));
					requireValid((flags & 0xe2) === 0);
					const surface = frame || this;
					requireValid((flags & 1) || length - 1 === surface.width * surface.height);
					alpha = true;
				} else if (type === "VP8 " || type === "VP8L") {
					requireValid(!animated && !image);
					let w, h;
					if (type === "VP8 ") {
						const p = this.take(10, stop);
						requireValid((v.getUint8(p) & 0x19) === 0x10 && this.u24(p + 3) === 0x2a019d &&
							(this.u24(p) >>> 5) <= length - 10);
						w = v.getUint16(p + 6, true) & 0x3fff;
						h = v.getUint16(p + 8, true) & 0x3fff;
					} else {
						const p = this.take(5, stop);
						requireValid(!alpha && v.getUint8(p) === 0x2f && !(v.getUint8(p + 4) & 0xe0));
						const bits = v.getUint32(p + 1, true);
						w = 1 + (bits & 0x3fff);
						h = 1 + ((bits >>> 14) & 0x3fff);
					}
					requireValid(stop > this.pos);
					if (start === 12) { this.canvas(w, h); }
					const expected = frame || this;
					requireValid(w === expected.width && h === expected.height);
					image = true;
				} else {
					requireValid(!frame && this.width && ["ICCP", "EXIF", "XMP "].includes(type));
					if (type === "EXIF") { this.exif(this.take(length, stop), stop); }
				}
				this.take(stop - this.pos, end, true);
				if (length & 1) { requireValid(v.getUint8(this.take(1, end)) === 0); }
			}
			requireValid(animated ? anim && this.frames : image);
		}

		webp() {
			this.take(12);
			requireValid(this.tag(0) === "RIFF" && this.tag(8) === "WEBP", "mismatch");
			requireValid(this.view.getUint32(4, true) === this.end - 8);
			this.webpChunks(this.end);
		}
	}

	function inspect(bytes, mime, constrained) {
		requireValid(types.has(mime), "format");
		requireValid(bytes instanceof Uint8Array && bytes.length > 0);
		requireValid(bytes.length <= maxBytes, "size");
		const reader = new Reader(bytes, constrained);
		switch (mime) {
		case "image/jpeg": reader.jpeg(); break;
		case "image/png": reader.png(); break;
		case "image/gif": reader.gif(); break;
		case "image/webp": reader.webp(); break;
		}
		const { width, height, swapped, frames, inspected } = reader;
		return { width, height, swapped, frames: frames || 1, inspected };
	}

	return { supports: mime => types.has(mime), inspect, dimensions, verifyDecoded, Failure };
})();
