"use strict";

const { test } = require("node:test");
const assert = require("node:assert/strict");
const vm = require("node:vm");
const fs = require("node:fs");
const path = require("node:path");

const context = vm.createContext({
	AbortController, DOMException, setTimeout, clearTimeout, Error,
	checkAbort: signal => signal.throwIfAborted(),
	PreviewDisplayError: Error, abortError: () => new DOMException("cancelled", "AbortError"),
	awaitAbortable: (promise, signal) => new Promise((resolve, reject) => {
		const stop = () => reject(signal.reason);
		signal.addEventListener("abort", stop, { once: true });
		promise.then(resolve, reject).finally(() => signal.removeEventListener("abort", stop));
	}),
});
for (const name of ["pdf-search.js", "preview-pdf.js"]) {
	vm.runInContext(fs.readFileSync(path.join(__dirname, "../../internal/web/static/js", name), "utf8"), context);
}
const { Scheduler, pageNumber, policy, allocation, scaleFor } = vm.runInContext("PDFViewer", context);
const { indexItems, boxes, extract, Search, textBudget } = vm.runInContext("PDFSearch", context);

test("page validation accepts only bounded integers", () => {
	for (const value of ["", " ", "0", "-1", "3.5", "1e2", "7", "NaN", "Infinity", "99999999999999999"]) {
		assert.equal(pageNumber(value, 6), null);
	}
	assert.equal(pageNumber("06", 6), 6);
});

test("page fit and width fit are recomputed from rotated bounds, manual scale persists", () => {
	const base = { width: 900, height: 600 }, turned = { width: 600, height: 900 };
	assert.equal(scaleFor(base, "width", 1, 600, 400), 2 / 3);
	assert.equal(scaleFor(turned, "page", 1, 600, 400), 4 / 9);
	assert.equal(scaleFor(turned, "manual", 2, 600, 400), 2);
	assert.throws(() => scaleFor({ width: NaN, height: 1 }, "width", 1, 1, 1), /dimensions/);
});

test("canvas backing allocation enforces both profiles and DPR at the boundary", () => {
	for (const constrained of [false, true]) {
		const limit = policy(constrained);
		assert.equal(limit.thumbs, constrained ? 6 : 12);
		assert.equal(limit.dpr, constrained ? 1.5 : 2);
		assert.equal(limit.total, (constrained ? 8 : 16) * 1024 ** 2);
		assert.equal(limit.maxPage, (constrained ? 6 : 12) * 1024 ** 2);
		const width = 2048, height = limit.maxPage / width;
		const canvas = allocation({ width, height }, limit.maxPage, 1);
		assert.equal(canvas.width * canvas.height, limit.maxPage);
		assert.throws(() => allocation({ width, height: height + 1 }, limit.maxPage, 1), /pixel limit/);
		assert.throws(() => allocation({ width: Infinity, height: 1 }, limit.maxPage, 1), /pixel limit/);
		assert.throws(() => allocation({ width: 16385, height: 1 }, limit.maxPage, 1), /pixel limit/);
	}
});

test("main render cancels a thumbnail, replaces pending work and has priority", async () => {
	const queue = new Scheduler(), gate = Promise.withResolvers(), order = [];
	const thumb = queue.request(false, async signal => {
		order.push("thumb");
		await gate.promise;
		assert.equal(signal.aborted, true);
	});
	const old = queue.request(true, () => order.push("obsolete"));
	const main = queue.request(true, () => order.push("main"));
	const next = queue.request(false, () => order.push("next"));
	assert.equal(queue.active.main, false);
	gate.resolve();
	await Promise.all([thumb, old, main, next]);
	assert.deepEqual(order, ["thumb", "main", "next"]);
	assert.equal(queue.active, null);
	queue.stop();
	await queue.request(true, () => assert.fail("closed queue published"));
});

test("search normalizes Unicode and line breaks and projects matching text runs", () => {
	const items = [
		{ str: "Пейзаж", hasEOL: true, transform: [10, 0, 0, 10, 0, 10], width: 60, height: 10 },
		{ str: "Lake lake", transform: [10, 0, 0, 10, 0, 40], width: 90, height: 10 },
	];
	const result = indexItems(items, "пейзаж lake");
	assert.equal(result.hits.length, 1);
	assert.equal(indexItems(items, "lake").hits.length, 2);
	const viewport = { width: 100, height: 100, convertToViewportPoint: (x, y) => [100 - y, x] };
	const marks = boxes(result, "пейзаж lake", 0, viewport);
	assert.equal(marks.length, 2);
	assert.equal(marks[1].height, 40);
	assert.ok(marks[0].left > marks[1].left);
});

test("oversized runs and excessive matches are explicitly partial", () => {
	assert.equal(textBudget, 4 * 1024 ** 2);
	assert.ok(indexItems([{ str: "a".repeat(65537) }], "a").incomplete);
	const matches = indexItems([{ str: "a".repeat(30000) }], "a");
	assert.equal(matches.hits.length, 16384);
	assert.equal(matches.incomplete, true);
});

test("cancellation sends an Error to the text reader and releases its lock", async () => {
	let reason, released = false;
	const reader = {
		read: () => new Promise(() => {}),
		cancel(value) { reason = value; return Promise.resolve(); },
		releaseLock() { released = true; },
	};
	const controller = new AbortController();
	const pending = extract({ streamTextContent: () => ({ getReader: () => reader }) }, "x", controller.signal);
	controller.abort();
	await assert.rejects(pending, { name: "AbortError" });
	assert.ok(reason instanceof Error);
	assert.equal(released, true);
});

test("a superseded extraction cannot publish results into the current search", async () => {
	const gate = Promise.withResolvers(), controller = new AbortController();
	const search = Object.create(Search.prototype);
	search.pdf = { doc: { numPages: 1, getPage: () => gate.promise }, current: () => true };
	search.matches = [];
	search.status = { textContent: "Searching…" };
	const pending = search.scan("old", controller.signal);
	controller.abort();
	gate.resolve({ streamTextContent: () => assert.fail("stale extraction") });
	await pending;
	assert.equal(search.status.textContent, "Searching…");
	assert.deepEqual(search.matches, []);
});

test("scratch canvas reset and destruction account for all simultaneous surfaces", () => {
	const { Viewer, canvasFactory } = vm.runInContext("PDFViewer", context);
	const canvas = () => ({ width: 0, height: 0, style: {}, getContext: () => ({}) });
	context.document = { createElement: canvas };
	const pdf = Object.create(Viewer.prototype);
	pdf.current = () => true;
	pdf.canvas = canvas();
	pdf.canvas.width = pdf.canvas.height = 10;
	pdf.scratch = new Set();
	pdf.budget = { total: 250 };
	pdf.thumbs = { rows: new Map([[1, { canvas: { width: 5, height: 10 } }]]) };
	const Factory = canvasFactory(pdf);
	const factory = new Factory();
	const pair = factory.create(10, 10);
	assert.throws(() => factory.reset(pair, 11, 10), /budget/);
	assert.equal(pair.canvas.width, 0);
	factory.reset(pair, 5, 10);
	const old = pair.canvas;
	factory.destroy(pair);
	assert.equal(old.height, 0);
	assert.equal(pdf.scratch.size, 0);
	pdf.current = () => false;
	assert.throws(() => factory.create(1, 1), { name: "AbortError" });
});

test("zoom preserves CSS dimensions and releases scratch surfaces before retry", async () => {
	const { Surfaces, canvasFactory } = vm.runInContext("PDFViewer", context);
	const canvas = () => ({ width: 0, height: 0, style: {}, getContext: () => ({ setTransform() {}, clearRect() {} }) });
	context.window = { devicePixelRatio: 2 };
	context.document = { createElement: canvas };
	const main = canvas();
	const pdf = new Surfaces(main, false);
	pdf.current = () => true;
	const factory = new (canvasFactory(pdf))();
	const attempts = [];
	const page = {
		render() {
			attempts.push(main.width * main.height);
			factory.create(2134, 2898);
			return { promise: Promise.resolve() };
		},
	};
	const viewport = { width: 2048, height: 2780 };
	await pdf.paint(page, main, viewport, new AbortController().signal, false);
	assert.equal(attempts.length, 2);
	assert.ok(attempts[0] <= pdf.budget.maxPage);
	assert.ok(attempts[1] + 2134 * 2898 <= pdf.budget.total);
	assert.equal(main.style.width, "2048px");
	assert.equal(main.style.height, "2780px");
	assert.equal(pdf.scratch.size, 0);
});
