// Controlled HTTP and stream faults. Real server coverage uses the B.2 replay.
const { test } = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const previewFixture = require("./preview_fixture.cjs");
const scripts = ["preview-pdf.js", "app.js", "preview-transport.js"].map(name =>
	new vm.Script(fs.readFileSync(path.join(__dirname, "../../internal/web/static/js", name), "utf8"), { filename: name }));
const chunk = 64 * 1024, imageLimit = 16 * 1024 * 1024, pdfLimit = 32 * 1024 * 1024;
const hash = "a".repeat(64), changed = "b".repeat(64);
const image = { id: "image", size: 3, mime: "image/png", sha256: hash };
const pdf = { id: "pdf", size: chunk * 2 + 1, mime: "application/pdf", sha256: hash };

function fixture(file = image) {
	const session = { read: () => credentials };
	let credentials = { access: "synthetic", epoch: "one" }, active = true;
	const controller = new AbortController();
	const requests = [];
	const location = { origin: "http://preview.test" };
	class LocalRequest extends Request {
		constructor(input, options) { super(new URL(input, location.origin), options); }
	}
	const ctx = vm.createContext({
		CloudSession: { create: () => session }, window: { location, addEventListener() {} },
		document: { addEventListener() {} }, Request: LocalRequest, URL, Headers, FormData, Blob,
		URLSearchParams, Uint8Array, AbortController, DOMException, setTimeout, clearTimeout,
	});
	for (const script of scripts) { script.runInContext(ctx); }
	const elements = previewFixture(ctx);
	const options = { file, current: () => active, epoch: "one", signal: controller.signal,
		limit: file.mime === pdf.mime ? pdfLimit : imageLimit };
	const transport = ctx.createPreviewTransport(options);
	const h = { ctx, transport, session, controller, requests, elements,
		invalidate() { active = false; }, change(value) { credentials = value; },
		respond: () => reply(file, new Uint8Array(file.size)),
	};
	ctx.fetch = async request => { requests.push(request); return h.respond(request); };
	return h;
}

function reply(file, body, overrides = {}, status = 200) {
	const headers = new Headers({ "Content-Type": file.mime, "X-Content-SHA256": hash });
	for (const [k, v] of Object.entries(overrides)) {
		if (v === null) { headers.delete(k); } else { headers.set(k, v); }
	}
	return new Response(body, { status, headers });
}

function partial(begin, end, overrides = {}, body = new Uint8Array(end - begin), status = 206) {
	return reply(pdf, body, { "Content-Range": `bytes ${begin}-${end - 1}/${pdf.size}`, ...overrides }, status);
}

test("full content uses a single authenticated GET and accepts absent or exact length", async () => {
	for (const length of [null, "3"]) {
		const h = fixture();
		h.respond = () => reply(image, "abc", { "Content-Length": length, "Content-Encoding": "identity" });
		assert.equal(Buffer.from(await h.transport.full()).toString(), "abc");
		assert.equal(h.requests.length, 1);
		const [req] = h.requests;
		assert.equal(req.method, "GET");
		assert.equal(req.url, "http://preview.test/api/v1/files/image/content");
		assert.equal(req.headers.get("Authorization"), "Bearer synthetic");
		assert.equal(req.headers.get("Range"), null);
		assert.equal(req.redirect, "error");
		assert.equal(req.cache, "no-store");
	}
});

test("exact image limit, invalid metadata and file caps before fetch", async () => {
	const h = fixture({ ...image, size: imageLimit });
	assert.equal((await h.transport.full()).byteLength, imageLimit);
	for (const size of [0, -1, 0.1, NaN, Infinity, "3", Number.MAX_SAFE_INTEGER + 1, imageLimit + 1]) {
		const bad = fixture({ ...image, size });
		await assert.rejects(bad.transport.full(), { code: "limit" });
		assert.equal(bad.requests.length, 0);
	}
	const bad = fixture({ ...pdf, size: pdfLimit + 1 });
	await assert.rejects(bad.transport.range(0, 1), { code: "limit" });
	assert.equal(bad.requests.length, 0);
});

for (const [label, headers, code] of [
	["malformed length", { "Content-Length": "3x" }, "unsupported"],
	["negative length", { "Content-Length": "-1" }, "unsupported"],
	["duplicate lengths", { "Content-Length": "3, 3" }, "unsupported"],
	["unsafe length", { "Content-Length": "9007199254740993" }, "limit"],
	["excess length", { "Content-Length": "4" }, "limit"],
	["short length", { "Content-Length": "2" }, "truncated"],
	["wrong MIME", { "Content-Type": "text/html" }, "unsupported"],
	["missing MIME", { "Content-Type": null }, "unsupported"],
	["unexpected encoding", { "Content-Encoding": "br" }, "unsupported"],
	["unexpected range", { "Content-Range": "bytes 0-2/3" }, "range"],
	["missing identity", { "X-Content-SHA256": null }, "identity"],
	["malformed identity", { "X-Content-SHA256": "abc" }, "identity"],
	["different identity", { "X-Content-SHA256": changed }, "identity"],
]) {
	test("full rejects " + label + " before consuming the stream", async () => {
		const h = fixture();
		let pulls = 0, cancels = 0;
		const stream = new ReadableStream({ pull() { pulls++; }, cancel() { cancels++; } }, { highWaterMark: 0 });
		h.respond = () => reply(image, stream, headers);
		await assert.rejects(h.transport.full(), { code });
		assert.deepEqual([pulls, cancels, stream.locked], [0, 1, false]);
	});
}

test("stream length is checked independently of headers, reader lock always released", async () => {
	for (const length of [null, "3"]) {
		for (const n of [2, 3, 4]) {
			const h = fixture();
			const stream = new ReadableStream({ start(c) {
				c.enqueue(new Uint8Array(1)); c.enqueue(new Uint8Array(n - 1)); c.close();
			} });
			h.respond = () => reply(image, stream, { "Content-Length": length });
			if (n === 3) { assert.equal((await h.transport.full()).length, 3); }
			else { await assert.rejects(h.transport.full(), { code: n < 3 ? "truncated" : "limit" }); }
			assert.equal(stream.locked, false);
		}
	}
});

test("read failures and error bodies never reach UI diagnostics", async () => {
	for (const [status, code] of [[401, "auth"], [403, "denied"], [404, "unavailable"], [410, "unavailable"],
		[503, "server"], [206, "unsupported"], [0, "network"]]) {
		const h = fixture();
		h.session.refresh = async () => ({ access: "rotated" });
		h.respond = () => {
			if (!status) { throw new Error("sensitive path"); }
			return reply(image, "sensitive path", {}, status);
		};
		await assert.rejects(h.transport.full(), error => error.code === code && !error.message.includes("sensitive"));
		assert.equal(h.requests.length, status === 401 ? 2 : 1);
	}
	const h = fixture();
	const stream = new ReadableStream({ pull(c) { c.error(new Error("sensitive path")); } });
	h.respond = () => reply(image, stream);
	await assert.rejects(h.transport.full(), e => e.code === "network" && !e.message.includes("sensitive"));
	assert.equal(stream.locked, false);
});

test("single-byte, exact boundary, aligned final chunk and short tail", async () => {
	for (const [size, begin, end] of [[1, 0, 1], [chunk, 0, chunk], [2 * chunk, chunk, 2 * chunk],
		[pdf.size, 2 * chunk, pdf.size], [chunk + 23, chunk, chunk + 23], [pdfLimit, pdfLimit - chunk, pdfLimit]]) {
		const h = fixture({ ...pdf, size });
		h.respond = () => partial(begin, end, { "Content-Range": `bytes ${begin}-${end - 1}/${size}`,
			"Content-Length": String(end - begin) });
		assert.equal((await h.transport.range(begin, end)).length, end - begin);
		assert.equal(h.requests[0].headers.get("Range"), `bytes=${begin}-${end - 1}`);
	}
});

test("invalid half-open ranges cannot initiate requests", async () => {
	const h = fixture(pdf);
	for (const [a, b] of [[-1, 1], [0, 0], [2, 1], [0, chunk + 1], [pdf.size, pdf.size + 1],
		[NaN, 1], [0, 0.5], [0, Infinity], [2 ** 53, 2 ** 53 + 2], [0, "1"]]) {
		await assert.rejects(h.transport.range(a, b), { code: "range" });
	}
	assert.equal(h.requests.length, 0);
});

for (const [label, status, headers, length, code] of [
	["full response", 200, {}, 2, "range"], ["unsatisfiable", 416, {}, 2, "range"],
	["absent", 206, { "Content-Range": null }, 2, "range"],
	["malformed", 206, { "Content-Range": "bytes */*" }, 2, "range"],
	["start", 206, { "Content-Range": "bytes 0-2/131073" }, 2, "range"],
	["end", 206, { "Content-Range": "bytes 1-3/131073" }, 2, "range"],
	["total", 206, { "Content-Range": "bytes 1-2/131072" }, 2, "range"],
	["truncation", 206, {}, 1, "truncated"], ["overrun", 206, {}, 3, "limit"],
	["malformed length", 206, { "Content-Length": "2e0" }, 2, "unsupported"],
	["length mismatch", 206, { "Content-Length": "3" }, 2, "limit"],
	["multipart", 206, { "Content-Type": "multipart/byteranges; boundary=x" }, 2, "unsupported"],
	["compressed", 206, { "Content-Encoding": "gzip" }, 2, "unsupported"],
	["missing hash", 206, { "X-Content-SHA256": null }, 2, "identity"],
	["changed hash", 206, { "X-Content-SHA256": changed }, 2, "identity"],
]) {
	test("range rejects " + label + " without fallback", async () => {
		const h = fixture(pdf);
		h.respond = () => partial(1, 3, headers, new Uint8Array(length), status);
		await assert.rejects(h.transport.range(1, 3), { code });
		assert.equal(h.requests.length, 1);
	});
}

test("first valid response pins an absent metadata hash across the document", async () => {
	const h = fixture({ ...pdf, sha256: undefined });
	h.respond = () => partial(0, 1);
	assert.equal((await h.transport.range(0, 1)).byteLength, 1);
	h.respond = () => partial(1, 2, { "X-Content-SHA256": changed });
	await assert.rejects(h.transport.range(1, 2), { code: "identity" });
});

test("abort, logout or account switch during a stream prevents delivery and releases the reader", {timeout: 2000}, async () => {
	for (const mode of ["abort", "logout", "switch", "replace"]) {
		const h = fixture();
		const entered = Promise.withResolvers();
		let cancels = 0;
		const stream = new ReadableStream({ pull(c) { entered.resolve(c); }, cancel() { cancels++; } }, {highWaterMark: 0});
		h.respond = () => reply(image, stream);
		const pending = h.transport.full();
		const controller = await entered.promise;
		if (mode === "abort") { h.controller.abort(); }
		else {
			if (mode === "replace") { h.invalidate(); }
			else { h.change(mode === "logout" ? null : { access: "other", epoch: "two" }); }
			controller.enqueue(new Uint8Array(3));
		}
		await assert.rejects(pending, { name: "AbortError" });
		await assert.rejects(h.transport.full(), { name: "AbortError" });
		assert.deepEqual([cancels, stream.locked, h.requests.length], [1, false, 1]);
	}
});

test("refresh replay requires a live generation, signal and original epoch", {timeout: 2000}, async () => {
	for (const mode of ["live", "abort", "replace", "switch"]) {
		const h = fixture(pdf), gate = Promise.withResolvers(), entered = Promise.withResolvers();
		h.session.refresh = () => { entered.resolve(); return gate.promise; };
		h.respond = () => h.requests.length === 1 ? new Response("private", { status: 401 }) : partial(0, 1);
		const pending = h.transport.range(0, 1);
		await entered.promise;
		if (mode === "abort") { h.controller.abort(); }
		if (mode === "replace") { h.invalidate(); }
		if (mode === "switch") { h.change({ epoch: "two", access: "other" }); }
		gate.resolve({ epoch: "one", access: "rotated" });
		if (mode === "live") {
			assert.equal((await pending).length, 1);
			assert.equal(h.requests.length, 2);
			assert.equal(h.requests[1].headers.get("Authorization"), "Bearer rotated");
			assert.equal(h.requests[1].headers.get("Range"), "bytes=0-0");
		} else {
			await assert.rejects(pending, {name: "AbortError"});
			assert.equal(h.requests.length, 1);
		}
	}
});

test("changed identity in a coalesced PDF range drops partial bytes, queue and task", async () => {
	const h = fixture(pdf), delivered = [], gate = Promise.withResolvers();
	let ranges, destroyed = 0;
	const page = {
		getViewport: () => ({width: 10, height: 10}),
		render: () => ({promise: Promise.resolve(), cancel() {}}),
	};
	h.ctx.getPDFJS = async () => ({
		PDFDataRangeTransport: class {
			onDataRange(offset, bytes) { delivered.push([offset, bytes.length]); }
		},
		getDocument({range}) {
			ranges = range;
			return {
				promise: Promise.resolve({getPage: async () => page, numPages: 1}),
				async destroy() { destroyed++; gate.resolve(); },
			};
		},
	});
	const blocks = [partial(0, chunk), partial(chunk, 2 * chunk),
		partial(2 * chunk, pdf.size, { "X-Content-SHA256": changed })];
	h.respond = () => blocks.shift();
	await h.ctx.openPreview(pdf);
	const owner = vm.runInContext("preview.active", h.ctx);
	assert.equal(owner.state, "ready");
	ranges.requestDataRange(chunk, pdf.size);
	ranges.requestDataRange(0, 1);
	await gate.promise;
	ranges.requestDataRange(1, 2);
	assert.equal(h.requests.length, 3);
	assert.equal(owner.state, "error");
	assert.equal(owner.controller.signal.aborted, true);
	assert.equal(owner.adapter, null);
	assert.match(h.elements.get("preview-error").textContent, /file has changed/);
	assert.equal(ranges.queue.length, 0);
	assert.equal(destroyed, 1);
	assert.deepEqual(delivered, []);
});

test("no concurrent read on one transport while a range is in flight", async () => {
	const h = fixture(pdf), gate = Promise.withResolvers();
	h.respond = () => gate.promise;
	const pending = h.transport.range(0,1);
	await assert.rejects(h.transport.range(1,2), {code:"unsupported"});
	gate.resolve(partial(0,1));
	assert.equal((await pending).length, 1);
	assert.equal(h.requests.length, 1);
});

test("invalid metadata hash aborts before the first request", async () => {
	for (const sha256 of ["", "a".repeat(63), "g".repeat(64), 1]) {
		const h = fixture({ ...image, sha256 });
		await assert.rejects(h.transport.full(), { code: "identity" });
		assert.equal(h.requests.length, 0);
	}
});

test("one allocation per checked response regardless of stream fragmentation", async () => {
	for (const size of [chunk, imageLimit]) {
		const h = fixture(size === chunk ? pdf : { ...image, size });
		const allocations = [];
		h.ctx.Uint8Array = class extends Uint8Array {
			constructor(length) { super(length); allocations.push(length); }
		};
		let left = size;
		const stream = new ReadableStream({ pull(c) {
			if (!left) { c.close(); return; }
			const n = Math.min(16383, left);
			c.enqueue(new Uint8Array(n));
			left -= n;
		} });
		h.respond = () => size === chunk ? partial(0, size, {}, stream) : reply(image, stream);
		const bytes = await (size === chunk ? h.transport.range(0, size) : h.transport.full());
		assert.equal(bytes.length, size);
		assert.deepEqual(allocations, [size]);
		assert.equal(stream.locked, false);
	}
});

test("PDF pending queue allows sixteen, rejects the seventeenth and clears on failure", {timeout: 2000}, async () => {
	const h = fixture(pdf), entered = Promise.withResolvers(), held = Promise.withResolvers();
	let ranges, destroyed = 0;
	h.ctx.getPDFJS = async () => ({
		PDFDataRangeTransport: class {},
		getDocument({range}) {
			ranges = range;
			entered.resolve();
			return { promise: new Promise(() => {}), async destroy() { destroyed++; } };
		},
	});
	h.respond = () => h.requests.length === 1 ? partial(0, chunk) : held.promise;
	const pending = h.ctx.openPreview(pdf);
	await entered.promise;
	ranges.requestDataRange(chunk, chunk + 1);
	for (let i = 0; i < 16; i++) { ranges.requestDataRange(i, i + 1); }
	assert.equal(ranges.queue.length, 16);
	assert.equal(h.requests.length, 2);
	ranges.requestDataRange(16, 17);
	held.resolve(partial(chunk, chunk + 1));
	await pending;
	assert.equal(vm.runInContext("preview.active.state", h.ctx), "error");
	assert.equal(destroyed, 1);
	assert.equal(ranges.queue.length, 0);
	assert.equal(h.requests.length, 2);
});

test("only the known worker-local parser rejection after Terminate is handled", () => {
	const code = fs.readFileSync(path.join(__dirname, "../../internal/web/static/js/preview-pdf-worker.mjs"), "utf8")
		.replace(/^export \* from .*;$/m, ""); // isolate the host listener from the vendor import
	const handlers = {};
	const origin = "https://preview.test";
	class WorkerGlobalScope {
		location = { origin };
		addEventListener(key, fn) { handlers[key] = fn; }
	}
	vm.runInNewContext(code, {self: new WorkerGlobalScope(), WorkerGlobalScope, Error});
	const send = (data, isTrusted = true) => handlers.message({ data, isTrusted });
	const terminate = { action: "Terminate", sourceName: "d3", targetName: "d3_worker", callbackId: 2, data: null };
	const message = "Worker was terminated";
	const site = origin + "/static/vendor/pdfjs/pdf.worker.min.mjs:27:1005970";
	const frame = "    at ensureNotTerminated (" + site + ")";
	const stack = "Error: " + message + "\n" + frame + "\n    at " + site;
	function suppressed(trace = stack, text = message, isTrusted = true) {
		const reason = new Error(text);
		reason.stack = trace;
		let prevented = false;
		handlers.unhandledrejection({ isTrusted, reason, preventDefault() { prevented = true; } });
		return prevented;
	}
	assert.equal(suppressed(), false);
	send(terminate);
	assert.equal(suppressed(), false, "no document");
	send({ action: "GetDocRequest", sourceName: "main", targetName: "worker", callbackId: 1,
		data: { docId: "d3", apiVersion: "6.5.438" } });
	send(terminate, false);
	assert.equal(suppressed(), false, "untrusted termination");
	for (const change of [{targetName: "d4_worker"}, {sourceName: "d4"}, {sourceName: "d4", targetName: "d4_worker"},
		{callback: 1}, {stream: 1}, {callbackId: undefined}, {data: {action: "Terminate"}}, {action: "Ready"}]) {
		send({ ...terminate, ...change });
		assert.equal(suppressed(), false, JSON.stringify(change));
	}
	send(terminate);
	assert.equal(suppressed(stack, message, false), false, "untrusted rejection");
	assert.equal(suppressed(stack, "Unexpected failure"), false);
	assert.equal(suppressed("other"), false);
	for (const name of ["parse", "render", "initialize"]) {
		assert.equal(suppressed(stack.replace(frame, "    at " + name + " (" + site + ")\n" + frame)), false, name);
	}
	assert.equal(suppressed(stack.replace("ensureNotTerminated", "other_ensureNotTerminated")), false);
	assert.equal(suppressed(stack.replace(origin, "https://other.test")), false);
	assert.equal(suppressed(stack.replace("1005970", "1005971")), false);
	assert.equal(suppressed(stack), true);
	assert.equal(suppressed("ensureNotTerminated@" + site + "\nnext@" + site), true);
	vm.runInNewContext(code, {self: {addEventListener() { assert.fail("window listener"); }}});
});

test("coalesced reads fill only a verified destination slice", async () => {
	const h = fixture(pdf);
	const target = new Uint8Array(8).fill(7);
	await assert.rejects(h.transport.range(0, 4, target), { code: "range" });
	assert.equal(h.requests.length, 0);
	h.respond = () => partial(0, 4, {}, new Uint8Array([1, 2, 3, 4]));
	const slice = target.subarray(2, 6);
	assert.equal(await h.transport.range(0, 4, slice), slice);
	assert.deepEqual([...target], [7, 7, 1, 2, 3, 4, 7, 7]);
});
