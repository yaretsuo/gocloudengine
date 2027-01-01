"use strict";

const test = require("node:test");
const assert = require("node:assert/strict");
const vm = require("node:vm");
const fs = require("node:fs");
const path = require("node:path");
const { webcrypto, createHash } = require("node:crypto");

const source = fs.readFileSync(path.join(__dirname, "../../internal/web/static/js/transfers.js"), "utf8");
const id = "00000000-0000-4000-8000-000000000001";
const operation = () => ({ epoch: "a", name: "test", size: 6, requestID: id });
const remote = (state = "pending", confirmed_bytes = 0) => ({
	id, state, name: "test", size: 6, confirmed_bytes, chunk_bytes: 3, prefix_sha256: "00".repeat(32),
});

function setup() {
	const controller = new AbortController();
	const context = vm.createContext({
		session: { read: () => ({ epoch: "a" }) }, navigator: { onLine: true },
		crypto: webcrypto, AbortController, activeTransfers: new Set(), baseView: "drive",
		abortError: () => new DOMException("cancelled", "AbortError"), checkAbort: signal => signal.throwIfAborted(),
		errorMessage: e => e.message, reloadListing() {}, loadProfile() {},
	});
	vm.runInContext(source, context);
	context.navigator.locks = { request: (key, options, task) => task({}) };
	context.renderTransfer = () => {};
	context.transferDelay = async () => {};
	context.updateTransfer = (t, phase) => { t.phase = phase; };
	return { c: context, t: operation(), signal: controller.signal };
}

test("terminal states cannot be resumed and verification cannot be paused", () => {
	const { c } = setup();
	for (const phase of ["complete", "closed", "verifying"]) {
		assert.equal(c.canTransition(phase, "paused"), false);
		assert.equal(c.canTransition(phase, "queued"), false);
	}
	for (const [from, to] of [["uploading", "paused"], ["paused", "queued"], ["failed", "queued"],
		["recovery", "queued"], ["verifying", "cancelling"], ["cancelling", "complete"]]) {
		assert.ok(c.canTransition(from, to));
	}
});

test("overall progress counts confirmed bytes only and excludes cancelled rows", () => {
	const { c } = setup();
	const rows = [
		{ phase: "queued", size: 5 }, { phase: "uploading", size: 10, sent: 7, remote: { confirmed_bytes: 3 } },
		{ phase: "complete", size: 5, remote: { confirmed_bytes: 5 } }, { phase: "closed", size: 50 },
	];
	assert.deepEqual({ ...c.overallProgress(rows) }, { percent: 40, active: 1, queued: 1, complete: 1 });
	assert.equal(c.overallProgress([]).percent, null);
});

test("ETA needs stable measurements, a known size and active transmission", () => {
	const { c, t } = setup();
	Object.assign(t, { phase: "uploading", size: 11000 });
	for (let i = 0; i < 3; i++) {
		assert.equal(c.remainingSeconds(t, 1000), null);
		c.measureRate(t, 1000, 1000);
	}
	assert.equal(c.remainingSeconds(t, 1000), 10);
	for (const phase of ["paused", "verifying"]) {
		assert.equal(c.remainingSeconds({ ...t, phase }, 1000), null);
	}
	assert.equal(c.remainingSeconds({ ...t, size: undefined }, 1000), null);
	c.measureRate(t, 2000, 1000);
	assert.equal(t.rate, 1350);
	assert.equal(c.remainingSeconds(t, 1000), null);
	c.measureRate(t, 1000, 1);
	assert.equal(t.rate, 0);
});

test("partial commits, changed session, folder and rollback are rejected", () => {
	const { c, t } = setup();
	assert.equal(c.validSession(remote("committed", 3)), false);
	assert.equal(c.validSession(remote("pending", 2)), false);
	c.acceptSession(t, remote("pending", 3));
	for (const change of [{ id: id.slice(0, -1) + "2" }, { folder_id: id }, { name: "other" }, { confirmed_bytes: 0 }, { chunk_bytes: 4 }]) {
		assert.throws(() => c.acceptSession(t, { ...t.remote, ...change }), { code: "invalid_session" });
	}
});

test("late callbacks cannot publish after abort, disposal or owner change", async () => {
	const { c, t, signal } = setup();
	const controller = new AbortController();
	controller.abort();
	for (const change of [{ controller }, { disposed: true }, { epoch: "b" }]) {
		assert.throws(() => c.acceptSession({ ...t, ...change }, remote()), { name: "AbortError" });
	}
	await assert.rejects(c.retryTransfer(t, signal, async () => { t.epoch = "b"; return remote(); }), { name: "AbortError" });
});

test("reselection checks chained digest even for identical name and size", async () => {
	const { c, t, signal } = setup();
	const hash = bytes => createHash("sha256").update(bytes).digest();
	const r = remote("pending", 3);
	r.prefix_sha256 = hash(Buffer.concat([Buffer.alloc(32), hash("abc")])).toString("hex");
	t.reselected = true;
	t.file = new File(["bad123"], "test");
	await assert.rejects(c.verifySelectedPrefix(t, r, signal), { code: "wrong_file" });
	t.file = new File(["abc123"], "other");
	await assert.rejects(c.verifySelectedPrefix(t, r, signal), { code: "wrong_file" });
	t.file = new File(["abc123"], "test");
	await c.verifySelectedPrefix(t, r, signal);
	assert.equal(t.verified, r);
});

test("retry budget applies to transient errors only", async () => {
	const { c, t, signal } = setup();
	for (const [status, count] of [[429, 6], [502, 6], [403, 1], [413, 1]]) {
		let attempts = 0;
		await assert.rejects(c.retryTransfer(t, signal, () => {
			attempts++;
			throw c.transferError("http", "test", status);
		}), { status });
		assert.equal(attempts, count);
	}
});

test("ambiguous create looks up request before reusing the same key", async () => {
	for (const found of [true, false]) {
		const { c, t, signal } = setup();
		const log = [];
		c.uploadJSON = async (url, _, options) => {
			log.push(options ? JSON.parse(options.body).request_id : url);
			if (log.length === 1) { throw c.transferError("network"); }
			if (!options && !found) { throw c.transferError("missing", "test", 404); }
			return remote();
		};
		assert.equal((await c.createUpload(t, signal)).id, id);
		assert.deepEqual(log, [id, "/api/v1/upload-sessions/requests/" + id, ...(found ? [] : [id])]);
	}
});

test("lost finalize receipt reconciles committed state without repost", async () => {
	const { c, t, signal } = setup();
	t.remote = remote("ready", 6);
	const calls = [];
	c.uploadJSON = async (url, _, options) => {
		calls.push(options?.method || "GET");
		if (calls.length === 1) { throw c.transferError("network"); }
		return remote("committed", 6);
	};
	await c.finalizeTransfer(t, t.remote, signal);
	assert.deepEqual(calls, ["POST", "GET"]);
	assert.equal(t.phase, "complete");
});

test("commit wins cancellation and missing create stays unresolved", async () => {
	const { c, t } = setup();
	t.remote = remote("verifying", 6);
	c.uploadJSON = async () => remote("committed", 6);
	await c.cancelTransfer(t);
	assert.equal(t.phase, "complete");
	const unknown = { ...operation(), createAttempted: true };
	c.uploadJSON = async () => { throw c.transferError("missing", "test", 404); };
	await c.cancelTransfer(unknown);
	assert.equal(unknown.phase, "recovery");
	assert.equal(c.activeTransfers.size, 0);
});

test("exclusive takeover refuses a busy lock and checks epoch inside lock", async () => {
	const { c, t, signal } = setup();
	t.remote = remote();
	let writes = 0;
	const send = () => writes++;
	c.navigator.locks.request = (key, options, task) => {
		assert.ok(options.ifAvailable);
		assert.equal(key, "gce.upload." + id);
		return task(null);
	};
	await assert.rejects(c.withUploadLock(t, signal, send), { code: "other_tab" });
	c.navigator.locks.request = (key, options, task) => { t.epoch = "b"; return task({}); };
	await assert.rejects(c.withUploadLock(t, signal, send), { name: "AbortError" });
	delete c.navigator.locks;
	await assert.rejects(c.withUploadLock(t, signal, send), { code: "coordination" });
	assert.equal(writes, 0);
});

test("a new selection cannot inherit a verified multi-part prefix", async () => {
	const { c, t, signal } = setup();
	const hash = bytes => createHash("sha256").update(bytes).digest();
	const r = { ...remote("pending", 6), size: 9 };
	const first = hash(Buffer.concat([Buffer.alloc(32), hash("abc")]));
	r.prefix_sha256 = hash(Buffer.concat([first, hash("def")])).toString("hex");
	t.reselected = true;
	t.file = new File(["abcdefghi"], "test");
	await c.verifySelectedPrefix(t, r, signal);
	t.file = new File(["abcDefghi"], "test");
	await assert.rejects(c.verifySelectedPrefix(t, r, signal), { code: "wrong_file" });
	t.file = new File(["abcdef"], "test");
	await assert.rejects(c.verifySelectedPrefix(t, r, signal), { code: "wrong_file" });
});
