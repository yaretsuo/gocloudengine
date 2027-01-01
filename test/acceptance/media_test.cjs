"use strict";

const assert = require("node:assert/strict");
const { test } = require("node:test");
const vm = require("node:vm");
const fs = require("node:fs");
const path = require("node:path");

function fixture(overrides = {}) {
	const context = vm.createContext({ TextDecoder, PreviewDisplayError: Error, ...overrides });
	vm.runInContext(fs.readFileSync(path.join(__dirname, "../../internal/web/static/js/preview-media.js"), "utf8"), context);
	return vm.runInContext("PreviewMedia", context);
}

test("classifies only explicitly supported MIME types", () => {
	const { kind } = fixture();
	for (const mime of ["text/html", "text/javascript", "image/svg+xml", "text/xml", "application/octet-stream", "video/test", ""]) {
		assert.equal(kind({ mime, name: "video.mp4" }), null);
	}
	assert.equal(kind({ mime: "TEXT/PLAIN; charset=UTF-8" }), "text");
	assert.equal(kind({ mime: "audio/wave" }), "audio");
	assert.equal(kind({ mime: "video/webm" }), "video");
});

test("strict streaming decoder handles UTF-8 and UTF-16 BOMs, split surrogates and incomplete previews", () => {
	const { decode, decoder } = fixture();
	const value = "世界 🌊\nПривет";
	for (const bytes of [Buffer.from(value), Buffer.from("\ufeff" + value),
		Buffer.from("\ufeff" + value, "utf16le"), Buffer.from("\ufeff" + value, "utf16le").swap16()]) {
		for (let i = 3; i < bytes.length; i++) {
			const reader = decoder(bytes);
			assert.equal(decode(reader, bytes.subarray(0, i), false) + decode(reader, bytes.subarray(i), true), value);
		}
	}
	const partial = Buffer.from([97, 240, 159]);
	assert.equal(decode(decoder(partial), partial, false), "a");
	for (const bytes of [partial, Buffer.from([255]), Buffer.from([0]), Buffer.from([255, 254, 1])]) {
		assert.throws(() => decode(decoder(bytes), bytes, true), /encoding|binary/);
	}
});

test("late text read cannot publish into the next generation", async () => {
	const gate = Promise.withResolvers();
	const panel = { addEventListener() {}, append() { assert.fail("stale text"); } };
	const view = { controller: new AbortController(), file: { size: 1 } };
	const { openText } = fixture({
		document: { getElementById: () => panel }, PDF_RANGE_BYTES: 65536,
		canUsePreview: () => !view.controller.signal.aborted,
		createPreviewTransport: () => ({ range: () => gate.promise }),
	});
	const pending = openText(view);
	view.controller.abort();
	panel.textContent = "next";
	gate.resolve(Buffer.from("a"));
	await pending;
	assert.equal(panel.textContent, "next");
	assert.notEqual(view.state, "ready");
});

test("late media issuance revokes the grant without setting src or scheduling a renewal", async () => {
	const gate = Promise.withResolvers();
	const view = { file: { id: "fixture" }, controller: new AbortController() };
	const calls = [];
	const player = {
		pause() {}, removeAttribute() {}, load() {}, remove() {},
		set src(value) { assert.fail("stale media"); },
	};
	const { openPlayer } = fixture({
		document: { getElementById: () => ({}), createElement: () => player },
		clearTimeout, setTimeout: () => assert.fail("stale timer"),
		canUsePreview: () => !view.controller.signal.aborted,
		fetchWithAuth: () => gate.promise,
		fetch: async (url, init) => calls.push([url, init.method]),
		abortError: () => new Error("cancelled"),
	});
	const pending = openPlayer(view, "video");
	view.controller.abort();
	const id = "12345678-4321-4321-1234-123456789012";
	gate.resolve({ ok: true, json: async () => ({ id, ttl: 60 }) });
	await assert.rejects(pending, /cancelled/);
	assert.deepEqual(calls, [["/api/v1/media/" + id, "DELETE"]]);
});
