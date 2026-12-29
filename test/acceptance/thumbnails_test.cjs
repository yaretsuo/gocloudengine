"use strict";

const { test } = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const code = fs.readFileSync(path.join(__dirname, "../../internal/web/static/js/thumbnails.js"), "utf8");

function fixture() {
	const state = { epoch: "one", access: true };
	const pending = [], live = new Set();
	let observer, reads = 0, decoded = 0;
	const context = vm.createContext({
		session: { read: () => state }, AbortController, Blob, setTimeout, clearTimeout,
		window: { addEventListener() {} },
		document: { getElementById: () => ({ addEventListener() {} }) },
		IntersectionObserver: class {
			constructor(callback) { observer = callback; }
			observe() {}
			unobserve() {}
			disconnect() {}
		},
		Image: class { remove() {} removeAttribute() {} },
		URL: {
			createObjectURL(blob) { const url = Symbol(); live.add(url); return url; },
			revokeObjectURL(url) { assert.ok(live.delete(url)); },
		},
		PreviewImage: {
			supports: mime => mime === "image/png",
			inspect: () => ({ width: 2049, height: 2048, frames: 1 }),
		},
		createImageBitmap() { decoded++; },
		createPreviewTransport: () => ({ full() { reads++; return new Uint8Array(4); } }),
		api: async url => ({ ok: true, data: file(url.split("/").pop()) }),
	});
	vm.runInContext(code, context);
	const scheduler = context.makeThumbnailObserver();
	scheduler.setVisible("files");
	function file(id) { return { id, size: 12, mime: "image/png", sha256: "a".repeat(64) }; }
	function card(id) {
		const icon = { after() {}, setAttribute() {}, removeAttribute() {} };
		const target = { isConnected: true, querySelector: () => icon };
		scheduler.watch(target, file(id));
		return { target, isIntersecting: true };
	}
	function delay() {
		context.generateThumbnail = (item, epoch, signal) => new Promise(resolve => {
			pending.push({ signal, resolve: () => resolve(new Blob(["image"])) });
		});
	}
	return { context, scheduler, file, card, delay, pending, state, live, notify: entries => observer(entries),
		reads: () => reads, decoded: () => decoded };
}
const settle = () => new Promise(resolve => setImmediate(resolve));

test("LRU promotes hits and enforces both independent bounds", () => {
	const cache = fixture().context.thumbnailCache();
	for (let i = 0; i < 48; i++) { cache.put(i, { size: 1 }); }
	cache.get(0);
	cache.put(48, { size: 1 });
	assert.equal(cache.stats().entries, 48);
	assert.equal(cache.get(1), undefined);
	assert.ok(cache.get(0));
	for (let i = 0; i < 20; i++) { cache.put(i, { size: 256 * 1024 }); }
	assert.equal(cache.stats().bytes, 3 * 1024 * 1024);
	assert.equal(cache.stats().entries, 12);
	cache.clear();
	assert.equal(cache.stats().bytes, 0);
});

test("epoch, file and content changes isolate cached rasters", () => {
	const { context, file } = fixture();
	const key = context.thumbnailKey;
	const a = file("A");
	assert.equal(new Set([key(a, "one"), key(a, "two"), key(file("B"), "one"),
		key({ ...a, sha256: "b".repeat(64) }, "one")]).size, 4);
});

test("bounded visibility, cancellation and late completion after navigation", async () => {
	const f = fixture();
	f.delay();
	f.notify(Array.from({ length: 1000 }, (_, i) => f.card(String(i))));
	assert.equal(f.scheduler.stats().queued, 24);
	assert.equal(f.pending.length, 2);
	f.scheduler.clear();
	for (const job of f.pending) { assert.ok(job.signal.aborted); job.resolve(); }
	await settle();
	assert.equal(f.live.size, 0);
	assert.equal(f.scheduler.stats().jobs, 0);
	assert.equal(f.scheduler.stats().entries, 0);
});

test("duplicate cards share one generation and release every URL", async () => {
	const f = fixture();
	f.delay();
	f.notify([f.card("A"), f.card("A")]);
	assert.equal(f.pending.length, 1);
	f.pending[0].resolve();
	await settle();
	assert.equal(f.pending.length, 1);
	assert.equal(f.live.size, 2);
	f.scheduler.reset();
	assert.equal(f.live.size, 0);
	assert.equal(f.scheduler.stats().bytes, 0);
});

test("account switch rejects an uncancellable decode", async () => {
	const f = fixture();
	f.delay();
	f.notify([f.card("A")]);
	f.state.epoch = "two";
	f.pending[0].resolve();
	await settle();
	assert.equal(f.live.size, 0);
	assert.equal(f.scheduler.stats().entries, 0);
});

test("oversized encoded and decoded sources never reach the decoder", async () => {
	const f = fixture();
	const generate = size => f.context.generateThumbnail({ ...f.file("A"), size }, "one", new AbortController().signal, () => true);
	await generate(4 * 1048576 + 1);
	assert.equal(f.reads(), 0);
	await generate(4096);
	assert.equal(f.reads(), 1);
	assert.equal(f.decoded(), 0);
});

test("late first page export cannot survive invalidation or close", () => {
	for (const action of ["invalidate", "close"]) {
		const f = fixture();
		const c = new AbortController();
		let finish;
		f.scheduler.rememberPDF({ ...f.file("P"), mime: "application/pdf" }, "one", c.signal,
			{ width: 150, height: 160, toBlob(done) { finish = done; } });
		if (action === "close") { c.abort(); } else { f.scheduler.invalidate(); }
		finish(new Blob(["png"]));
		assert.equal(f.scheduler.stats().entries, 0);
		assert.equal(f.scheduler.stats().jobs, 0);
	}
});

test("rapid enter and exit in the same delivery leaves no work", () => {
	const f = fixture();
	f.delay();
	const entry = f.card("A");
	f.notify([entry, { ...entry, isIntersecting: false }]);
	assert.equal(f.pending.length, 0);
	assert.equal(f.scheduler.stats().queued, 0);
});

test("initial traffic reservation stops the third MiB before a read", async () => {
	const f = fixture();
	let refill;
	f.context.setTimeout = cb => { refill = cb; return 1; };
	f.context.generateThumbnail = async (item, epoch, signal, reserve) => {
		if (reserve(1048576)) { return new Blob(["small"]); }
	};
	f.notify(Array.from({ length: 10 }, (_, i) => f.card(String(i))));
	await settle();
	assert.equal(f.live.size, 2);
	assert.equal(f.scheduler.stats().traffic, 2097152);
	refill();
	await settle();
	assert.equal(f.live.size, 4);
	f.scheduler.reset();
});
