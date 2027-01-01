"use strict";

// A transport belongs to one immutable metadata snapshot. Its caller owns
// cancellation, scheduling, and publication. Never expose a server error body.
const previewMessages = {
	auth: "Sign in again to preview this file.",
	denied: "Access to this file was denied.",
	unavailable: "This file is unavailable.",
	unsupported: "Unsupported preview response.",
	limit: "Preview response exceeds its size limit.",
	range: "Server did not honor the requested file range.",
	identity: "The file has changed. Reopen it to try again.",
	truncated: "Incomplete preview response.",
	network: "Could not read the file. Check your connection and try again.",
	server: "The server could not deliver this preview.",
};

class PreviewTransportError extends Error {
	constructor(code, status) {
		super(status === 416 ? "File range is no longer available" : previewMessages[code]);
		this.name = "PreviewTransportError";
		this.code = code;
		this.status = status;
	}
}

function checkPreviewResponse(response, range, expected, mime) {
	const { status, headers } = response;
	if (status !== (range ? 206 : 200)) {
		const code = { 401: "auth", 403: "denied", 404: "unavailable", 410: "unavailable", 416: "range" }[status];
		throw new PreviewTransportError(code || (status >= 500 ? "server" : range ? "range" : "unsupported"), status);
	}
	if (headers.get("Content-Range") !== range) { throw new PreviewTransportError("range"); }
	const encoding = headers.get("Content-Encoding");
	const type = headers.get("Content-Type")?.split(";", 1)[0].trim().toLowerCase();
	if (response.redirected || !response.body || !type || type === "multipart/byteranges" || type !== mime ||
		(encoding !== null && encoding.toLowerCase() !== "identity")) {
		throw new PreviewTransportError("unsupported");
	}
	const length = headers.get("Content-Length");
	if (length !== null) {
		if (!/^\d+$/.test(length)) { throw new PreviewTransportError("unsupported"); }
		const n = Number(length);
		if (!Number.isSafeInteger(n) || n > expected) { throw new PreviewTransportError("limit"); }
		if (n < expected) { throw new PreviewTransportError("truncated"); }
	}
}

// Allocate exactly once from checked metadata, never from Content-Length.
// Cancellation must not depend on the underlying stream's cancel promise.
async function readPreviewBytes(response, expected, signal, check, destination) {
	const reader = response.body.getReader();
	let cancelled = false;
	const cancel = () => {
		if (cancelled) { return; }
		cancelled = true;
		void reader.cancel().catch(() => {});
	};
	signal.addEventListener("abort", cancel, { once: true });
	try {
		check();
		const bytes = destination ?? new Uint8Array(expected);
		let offset = 0;
		while (true) {
			const { done, value } = await reader.read();
			check();
			if (done) {
				if (offset !== expected) { throw new PreviewTransportError("truncated"); }
				return bytes;
			}
			if (value.byteLength > expected - offset) { throw new PreviewTransportError("limit"); }
			bytes.set(value, offset);
			offset += value.byteLength;
		}
	} catch (error) {
		cancel();
		throw error;
	} finally {
		signal.removeEventListener("abort", cancel);
		reader.releaseLock();
	}
}

function createPreviewTransport({ file, epoch, signal, current, limit }) {
	const { id, size } = file;
	const mime = String(file.mime || "").split(";", 1)[0].trim().toLowerCase();
	const digest = /^[0-9a-f]{64}$/;
	let identity = file.sha256;
	let busy = false;

	function check() {
		const credentials = session.read();
		if (signal.aborted || !current() || !credentials?.access || credentials.epoch !== epoch) {
			throw abortError();
		}
	}

	async function read(partial, begin, end, destination) {
		check();
		if (!Number.isSafeInteger(size) || size <= 0 || !Number.isSafeInteger(limit) || size > limit || (!partial && size > IMAGE_PREVIEW_BYTES)) {
			throw new PreviewTransportError("limit");
		}
		if (partial && (!Number.isSafeInteger(begin) || !Number.isSafeInteger(end) ||
			begin < 0 || end <= begin || end > size || end - begin > PDF_RANGE_BYTES)) {
			throw new PreviewTransportError("range");
		}
		if (!id || !mime || busy) { throw new PreviewTransportError("unsupported"); }
		if (identity != null && (typeof identity !== "string" || !digest.test(identity))) {
			throw new PreviewTransportError("identity");
		}
		const expected = end - begin;
		if (destination !== undefined && (!(destination instanceof Uint8Array) || destination.byteLength !== expected)) {
			throw new PreviewTransportError("range");
		}
		const range = partial ? `bytes ${begin}-${end - 1}/${size}` : null;
		const headers = partial ? { Range: `bytes=${begin}-${end - 1}` } : {};
		busy = true;
		let response;
		try {
			response = await fetchWithAuth(`/api/v1/files/${encodeURIComponent(id)}${file.historical ? "/versions/" + encodeURIComponent(file.version_id) : ""}/content`, {
				headers, signal, cache: "no-store", redirect: "error",
			}, check);
			check();
			checkPreviewResponse(response, range, expected, mime);
			// A server identity check, not a digest of the response body. Pin
			// the first response even when a listing had no metadata digest.
			const hash = response.headers.get("X-Content-SHA256");
			if (!digest.test(hash) || (identity != null && hash !== identity)) {
				throw new PreviewTransportError("identity");
			}
			identity = hash;
			const bytes = await readPreviewBytes(response, expected, signal, check, destination);
			check();
			return bytes;
		} catch (error) {
			if (response?.body && !response.bodyUsed) { void response.body.cancel().catch(() => {}); }
			check();
			if (error instanceof PreviewTransportError) { throw error; }
			throw new PreviewTransportError("network");
		} finally {
			busy = false;
		}
	}

	return {
		full: () => read(false, 0, size),
		range: (begin, end, destination) => read(true, begin, end, destination),
	};
}

// Existing EXIF prefix reader has a separate owner and may preview a prefix
// of a file larger than the viewer limit. Only expose the bounded range read.
function readFileRange(file, begin, end, signal, epoch) {
	return createPreviewTransport({
		file, signal, epoch, current: () => !signal.aborted, limit: Number.MAX_SAFE_INTEGER,
	}).range(begin, end);
}
