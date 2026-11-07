// Focused PDF.js parsing and app lifecycle tests. No browser rendering is
// claimed here: Node has no canvas; Chromium coverage lives in b7_e2e.py.
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import vm from "node:vm";
import { fileURLToPath } from "node:url";
import test from "node:test";

const root = new URL("../../", import.meta.url);
const vendor = new URL("internal/web/static/vendor/pdfjs/", root);
const fixture = await readFile(new URL("fixtures/preview.pdf", import.meta.url));
const app = await readFile(new URL("internal/web/static/js/app.js", root), "utf8");

// Only required by the display module's top-level constants. The parser tests
// never render or use matrix methods; this is not a canvas polyfill.
globalThis.DOMMatrix = class {};
const pdfjs = await import(new URL("pdf.min.mjs", vendor));
pdfjs.GlobalWorkerOptions.workerSrc = new URL("pdf.worker.min.mjs", vendor).href;

test("shipped API/worker parse two pages, text and drawing operators", { timeout: 10000 }, async () => {
	assert.equal(pdfjs.version, "6.5.438");
	const task = pdfjs.getDocument({
		data: new Uint8Array(fixture), useWasm: false, isEvalSupported: false,
		standardFontDataUrl: fileURLToPath(new URL("standard_fonts/", vendor)),
	});
	try {
		const doc = await task.promise;
		assert.equal(doc.numPages, 2);
		assert.equal(doc.loadingTask, task);
		for (let number = 1; number <= 2; number++) {
			const page = await doc.getPage(number);
			assert.equal(page.getViewport({ scale: 1.5 }).width, 150);
			const text = await page.getTextContent();
			assert.match(text.items.map(item => item.str).join(""), number === 1 ? /Page one/ : /Page two/);
			assert.ok((await page.getOperatorList()).fnArray.length > 0);
		}
	} finally {
		await task.destroy();
	}
	assert.equal(task.destroyed, true);
});

test("shipped worker rejects invalid PDFs and can be destroyed", { timeout: 10000 }, async () => {
	const task = pdfjs.getDocument({ data: new TextEncoder().encode("invalid PDF"), useWasm: false });
	try {
		await assert.rejects(task.promise, /Invalid PDF/);
	} finally {
		await task.destroy();
	}
	assert.equal(task.destroyed, true);
});

test("same-version no-WASM decoder modules can be imported", async () => {
	for (const name of ["jbig2", "openjpeg"]) {
		assert.equal(typeof (await import(new URL(`wasm/${name}_nowasm_fallback.js`, vendor))).default, "function");
	}
});

function deferred() {
	return Promise.withResolvers();
}

function ui() {
	const elements = new Map();
	const context2d = { setTransform() {}, clearRect() {} };
	const canvas = { width: 0, height: 0, style: {}, getContext: () => context2d };
	elements.set("pdf-canvas", canvas);
	for (const id of ["preview-pdf-wrap", "preview-spinner", "pdf-page-info", "pdf-zoom-info", "pdf-prev", "pdf-next"]) {
		elements.set(id, { hidden: false, textContent: "", clientWidth: 132 });
	}
	const context = vm.createContext({
		CloudSession: { create: () => ({ read: () => null }) },
		window: { addEventListener() {}, devicePixelRatio: 1.5 },
		document: { addEventListener() {}, getElementById: id => elements.get(id) },
		Uint8Array, AbortController,
	});
	vm.runInContext(app, context);
	return { context, canvas, elements };
}

function library(options = {}) {
	const draws = [];
	const page = {
		getViewport: ({ scale }) => ({ width: 100 * scale, height: 100 * scale }),
		render: args => { draws.push(args); return { promise: Promise.resolve(), cancel() {} }; },
	};
	const doc = { numPages: 2, getPage: async () => page }; // No removed doc.destroy().
	let calls = 0, destroys = 0, init;
	const task = {
		promise: options.promise || Promise.resolve(doc), destroyed: false,
		async destroy() { destroys++; this.destroyed = true; },
	};
	return {
		doc, task, draws,
		lib: { getDocument(args) { calls++; init = args; options.entered?.resolve(); return task; } },
		get calls() { return calls; }, get destroys() { return destroys; }, get init() { return init; },
	};
}

test("app keeps the task after load, uses HiDPI transform, navigates/zooms and destroys once", async () => {
	const { context, canvas, elements } = ui();
	const fake = library();
	context.getPDFJS = async () => fake.lib;
	await context.loadPDF(new Blob([fixture]), new AbortController());
	assert.equal(fake.destroys, 0, "resolved task must remain owned by the open preview");
	assert.equal(fake.init.useWasm, false);
	assert.equal(fake.init.isEvalSupported, false);
	for (const key of ["cMapUrl", "standardFontDataUrl", "wasmUrl"]) {
		assert.match(fake.init[key], /^\/static\/vendor\/pdfjs\//);
	}
	assert.equal(fake.draws[0].canvas, canvas);
	assert.deepEqual(Array.from(fake.draws[0].transform), [1.5, 0, 0, 1.5, 0, 0]);
	assert.match(elements.get("pdf-page-info").textContent, /1 из 2/);
	await context.goToPDFPage(1);
	assert.match(elements.get("pdf-page-info").textContent, /2 из 2/);
	const width = canvas.width;
	await context.changePDFZoom(1.2);
	assert.ok(canvas.width > width);
	context.clearPDFViewer();
	context.clearPDFViewer();
	assert.equal(fake.destroys, 1);
	assert.equal(canvas.width, 0);
});

test("abort during module loading never starts document parsing", async () => {
	const { context } = ui();
	const importing = deferred(), fake = library(), controller = new AbortController();
	context.getPDFJS = () => importing.promise;
	const pending = context.loadPDF(new Blob([fixture]), controller);
	controller.abort();
	importing.resolve(fake.lib);
	await pending;
	assert.equal(fake.calls, 0);
});

test("closing while parsing cannot resurrect the document or leak the task", async () => {
	const { context, elements } = ui();
	const parsing = deferred(), entered = deferred(), controller = new AbortController();
	const fake = library({ promise: parsing.promise, entered });
	context.getPDFJS = async () => fake.lib;
	const pending = context.loadPDF(new Blob([fixture]), controller);
	await entered.promise;
	controller.abort();
	context.clearPDFViewer();
	parsing.resolve(fake.doc);
	await pending;
	assert.equal(fake.destroys, 1);
	assert.equal(elements.get("preview-pdf-wrap").hidden, true);
	assert.equal(vm.runInContext("pdfDoc===null && pdfLoadingTask===null", context), true);
});

test("failed document loading releases its task", async () => {
	const { context } = ui();
	const parsing = deferred(), fake = library({ promise: parsing.promise });
	context.getPDFJS = async () => fake.lib;
	const pending = context.loadPDF(new Blob([fixture]), new AbortController());
	parsing.reject(new Error("invalid PDF"));
	await assert.rejects(pending, /invalid PDF/);
	assert.equal(fake.destroys, 1);
});
