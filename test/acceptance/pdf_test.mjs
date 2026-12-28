// Focused PDF.js parsing and app lifecycle tests. No browser rendering is
// claimed here: Node has no canvas; Chromium coverage lives in b7_e2e.py.
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import vm from "node:vm";
import { fileURLToPath } from "node:url";
import test from "node:test";
import previewFixture from "./preview_fixture.cjs";

const root = new URL("../../", import.meta.url);
const vendor = new URL("internal/web/static/vendor/pdfjs/", root);
const fixture = await readFile(new URL("fixtures/preview.pdf", import.meta.url));
const app = await readFile(new URL("internal/web/static/js/app.js", root), "utf8");
const viewer = await readFile(new URL("internal/web/static/js/preview-pdf.js", root), "utf8");
const transport = await readFile(new URL("internal/web/static/js/preview-transport.js", root), "utf8");
const pdfHeaders = { "Content-Type": "application/pdf", "X-Content-SHA256": "a".repeat(64) };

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
	let credentials = { epoch: "one", access: "access" };
	const context = vm.createContext({
		CloudSession: { create: () => ({ read: () => credentials }) },
		window: { addEventListener() {}, devicePixelRatio: 1.5 },
		document: { addEventListener() {} },
		Uint8Array, AbortController, Blob, DOMException, setTimeout, clearTimeout,
	});
	vm.runInContext(viewer, context);
	vm.runInContext(app, context);
	vm.runInContext(transport, context);
	const elements = previewFixture(context);
	const canvas = elements.get("pdf-canvas");
	context.startPDF = file => {
		const pending = context.openPreview({ ...file, mime: "application/pdf" });
		context.startedView = vm.runInContext("preview.active", context);
		context.startedPDF = context.startedView.adapter;
		return pending;
	};
    context.fetchWithAuth = async () => new Response(fixture,{status:206,headers:{...pdfHeaders,"Content-Range":`bytes 0-${fixture.length-1}/${fixture.length}`,"Content-Length":String(fixture.length)}});
	return { context, canvas, elements, session(value) { credentials = value; }, active: () => vm.runInContext("preview.active", context) };
}

async function drainPDF(context) {
	if (vm.runInContext("preview.retiring", context)) {
		await context.waitForPDFRelease(new AbortController().signal);
	}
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
		lib: { PDFDataRangeTransport: class { constructor(length,initialData) {this.length=length;this.initialData=initialData;} }, getDocument(args) { calls++; init = args; options.entered?.resolve(); return task; } },
		get calls() { return calls; }, get destroys() { return destroys; }, get init() { return init; },
	};
}

test("app keeps the task after load, uses HiDPI transform, navigates/zooms and destroys once", async () => {
	const { context, canvas, elements } = ui();
	const fake = library();
	context.getPDFJS = async () => fake.lib;
	await context.startPDF({id:"fixture",size:fixture.length});
	assert.equal(fake.destroys, 0, "resolved task must remain owned by the open preview");
	assert.equal(fake.init.useWasm, false);
	assert.equal(fake.init.isEvalSupported, false);
	for (const key of ["cMapUrl", "standardFontDataUrl", "wasmUrl"]) {
		assert.match(fake.init[key], /^\/static\/vendor\/pdfjs\//);
	}
	assert.equal(fake.draws[0].canvas, canvas);
	assert.deepEqual(Array.from(fake.draws[0].transform), [1.5, 0, 0, 1.5, 0, 0]);
	assert.match(elements.get("pdf-page-info").textContent, /Page 1 of 2/);
	await context.goToPDFPage(1);
	assert.match(elements.get("pdf-page-info").textContent, /Page 2 of 2/);
	const width = canvas.width;
	await context.changePDFZoom(1.2);
	assert.ok(canvas.width > width);
	context.closePreview();
	context.closePreview();
	assert.equal(fake.destroys, 1);
	assert.equal(canvas.width, 0);
});

test("abort during module loading never starts document parsing", async () => {
	const { context } = ui();
	const importing = deferred(), fake = library();
	context.getPDFJS = () => importing.promise;
	const pending = context.startPDF({id:"fixture",size:fixture.length});
	context.closePreview();
	assert.equal(context.startedView.controller.signal.aborted, true);
	importing.resolve(fake.lib);
	await pending;
	assert.equal(fake.calls, 0);
});

test("closing while parsing cannot resurrect the document or leak the task", {timeout:1000}, async () => {
	const { context, elements } = ui();
	const parsing = deferred(), entered = deferred();
	const fake = library({ promise: parsing.promise, entered });
	context.getPDFJS = async () => fake.lib;
	const pending = context.startPDF({id:"fixture",size:fixture.length});
	await entered.promise;
	context.closePreview();
	assert.equal(context.startedView.controller.signal.aborted, true);
	context.closePreview();
	await pending;
	parsing.resolve(fake.doc); // Late completion must not be required for cancel.
	await Promise.resolve();
	assert.equal(fake.destroys, 1);
	assert.equal(elements.get("preview-pdf-wrap").hidden, true);
	assert.equal(vm.runInContext("startedPDF.doc===null && startedPDF.pdfLoadingTask===null && !preview.active?.adapter", context), true);
});

test("cancel while first PDF page is pending settles without worker completion", {timeout:1000}, async () => {
    const {context}=ui(), page=deferred(), entered=deferred(), mock=library();
    mock.doc.getPage=()=>{entered.resolve();return page.promise;};
    context.getPDFJS=async()=>mock.lib;
    const pending=context.startPDF({id:'fixture',size:fixture.length});
    await entered.promise;
    context.closePreview();
    assert.equal(context.startedView.controller.signal.aborted, true);
    await pending;
    assert.equal(mock.destroys,1);
    assert.equal(vm.runInContext('startedPDF.doc===null && startedPDF.pdfLoadingTask===null && !preview.active?.adapter',context),true);
});

test("failed document loading releases its task", async () => {
	const { context } = ui();
	const parsing = deferred(), fake = library({ promise: parsing.promise });
	context.getPDFJS = async () => fake.lib;
	const pending = context.startPDF({id:"fixture",size:fixture.length});
	parsing.reject(new Error("invalid PDF"));
	await pending;
	assert.equal(context.startedView.state, "error");
	assert.match(context.document.getElementById("preview-error").textContent, /invalid PDF/);
	assert.equal(fake.destroys, 1);
});

test("oversized PDF canvas is rejected before allocation", async () => {
    const h=ui(), mock=library();
    mock.doc.getPage=async()=>({getViewport:()=>({width:50000,height:50000}),render(){throw Error('must not render');}});
    h.context.getPDFJS=async()=>mock.lib;
    await h.context.startPDF({id:'fixture',size:fixture.length});
    assert.equal(h.active().state, "error");
    assert.match(h.elements.get("preview-error").textContent, /pixel limit/);
    assert.equal(h.canvas.width,0);
    assert.equal(h.canvas.height,0);
    assert.equal(mock.destroys,1);
    assert.equal(vm.runInContext('startedPDF.doc===null && startedPDF.pdfLoadingTask===null && !preview.active?.adapter',h.context),true);
    h.context.closePreview();
});

test("shipped PDF.js parses app range transport beyond its initial chunk", {timeout:10000}, async () => {
    const {context}=ui();
    const original=fixture.toString();
    const xref=Number(original.match(/startxref\s+(\d+)/)[1]);
    const padding='%'+ ' '.repeat(160*1024)+'\n';
    const tail=original.slice(xref).replace(/startxref\s+\d+/,`startxref\n${xref+padding.length}`);
    const bytes=Buffer.from(original.slice(0,xref)+padding+tail);
    const requests=[];
    context.getPDFJS=async()=>pdfjs;
    context.renderPDFPage=async()=>{}; // Parser/range check, not canvas rendering.
    context.fetchWithAuth=async(_url,options)=>{
        const [,begin,end]=options.headers.Range.match(/^bytes=(\d+)-(\d+)$/).map(Number);
        requests.push([begin,end]);
        assert.ok(end-begin+1<=64*1024);
        return new Response(bytes.subarray(begin,end+1),{status:206,headers:{...pdfHeaders,
            'Content-Range':`bytes ${begin}-${end}/${bytes.length}`,
            'Content-Length':String(end-begin+1),
        }});
    };
    try{
        await context.startPDF({id:'fixture',size:bytes.length});
        assert.equal(vm.runInContext('preview.active.adapter.doc.numPages',context),2);
        assert.ok(requests.length>1,'must exercise range callbacks after first chunk');
        assert.ok(requests.some(([begin])=>begin>0));
    }finally{
        context.closePreview();
        await drainPDF(context);
    }
});

test("valid multi-megabyte PDF stream keeps bounded HTTP ranges", {timeout:10000}, async () => {
    const {context}=ui();
    const objects=Array.from(fixture.toString().matchAll(/\d+ 0 obj\n([\s\S]*?)\nendobj/g), m=>m[1]);
    const content=' '.repeat(2*1024*1024)+'0 0 100 100 re f\n';
    objects[3]=`<< /Length ${content.length} >>\nstream\n${content}endstream`;
    let source='%PDF-1.4\n'; const offsets=[0];
    for(let i=0;i<objects.length;i++){
        offsets.push(source.length); source+=`${i+1} 0 obj\n${objects[i]}\nendobj\n`;
    }
    const xref=source.length;
    source+=`xref\n0 8\n0000000000 65535 f \n`+offsets.slice(1).map(n=>`${String(n).padStart(10,'0')} 00000 n \n`).join('');
    source+=`trailer\n<< /Size 8 /Root 1 0 R >>\nstartxref\n${xref}\n%%EOF\n`;
    const bytes=Buffer.from(source); let chunks=0, largestRange=0;
    context.getPDFJS=async()=>({...pdfjs,getDocument(options){
        const request=options.range.requestDataRange.bind(options.range);
        options.range.requestDataRange=(begin,end)=>{largestRange=Math.max(largestRange,end-begin);request(begin,end);};
        return pdfjs.getDocument(options);
    }});
    let rendered = false;
    context.renderPDFPage=async()=>{
        const doc=vm.runInContext('preview.active.adapter.doc',context);
        assert.ok((await (await doc.getPage(1)).getOperatorList()).fnArray.length>0);
        rendered = true;
    };
    context.fetchWithAuth=async(_url,options)=>{
        const [,begin,end]=options.headers.Range.match(/^bytes=(\d+)-(\d+)$/).map(Number);
        assert.ok(end-begin+1<=64*1024); chunks++;
        return new Response(bytes.subarray(begin,end+1),{status:206,headers:{...pdfHeaders,
            'Content-Range':`bytes ${begin}-${end}/${bytes.length}`, 'Content-Length':String(end-begin+1),
        }});
    };
    try{
        await context.startPDF({id:'fixture',size:bytes.length});
        // openPreview handles adapter exceptions by showing an error instead of rejecting.
        assert.equal(context.startedView.state, "ready", context.document.getElementById("preview-error").textContent);
        assert.ok(rendered, "the page operator list must have been checked");
        assert.ok(chunks>32,'must retrieve actual large content stream, not only the xref');
        assert.ok(largestRange>1024*1024,'regression must exercise a coalesced range beyond the old 1 MiB cap');
        assert.ok(largestRange<=32*1024*1024);
    } finally {
        context.closePreview();
        await drainPDF(context);
    }
});

const pdfFile = id => ({ id, name: id + ".pdf", size: fixture.length, mime: "application/pdf" });

test("switch while rendering detaches canvas and waits for destroy; only latest generation starts", { timeout: 1500 }, async () => {
	const h = ui(), { context } = h;
	const drawing = deferred(), entered = deferred(), release = deferred();
	const first = library(), last = library();
	let imports = 0, cancels = 0, destroys = 0;
	context.getPDFJS = async () => ++imports === 1 ? first.lib : last.lib;
	first.task.destroy = () => { destroys++; return release.promise; };
	const page = await first.doc.getPage(1);
	page.render = () => {
		entered.resolve();
		return { promise: drawing.promise, cancel() { cancels++; } };
	};
	const a = context.openPreview(pdfFile("a"));
	await entered.promise;
	const owner = h.active();
	const b = context.openPreview(pdfFile("b"));
	const skipped = h.active();
	const c = context.openPreview(pdfFile("c"));
	await Promise.all([a, b]);
	assert.equal(cancels, 1);
	assert.equal(destroys, 1);
	assert.equal(imports, 1);
	assert.equal(owner.state, "closed");
	assert.equal(skipped.state, "closed");
	assert.ok(owner.generation < skipped.generation && skipped.generation < h.active().generation);
	assert.equal(h.canvas.width, 0);
	assert.equal(h.active().state, "loading");
	release.resolve();
	await c;
	drawing.reject(new Error("delayed rendering failure"));
	await new Promise(resolve => setImmediate(resolve));
	assert.equal(imports, 2);
	assert.equal(h.active().state, "ready");
	assert.equal(h.elements.get("preview-file-name").textContent, "c.pdf");
	assert.notEqual(h.elements.get("pdf-canvas"), h.canvas);
	assert.ok(h.elements.get("pdf-canvas").width);
	assert.equal(h.elements.get("preview-error").hidden, true);
	context.closePreview();
	await drainPDF(context);
	assert.equal(last.destroys, 1);
});

test("close cancels streaming PDF Range, ignores queued and late range requests", { timeout: 1500 }, async () => {
	const h = ui(), mock = library();
	h.context.getPDFJS = async () => mock.lib;
	await h.context.openPreview(pdfFile("a"));
	let requests = 0, cancelled = 0;
	const entered = deferred();
	const body = new ReadableStream({ pull() { entered.resolve(); }, cancel() { cancelled++; } }, { highWaterMark: 0 });
	h.context.fetchWithAuth = async () => {
		requests++;
		return new Response(body, { status: 206, headers: { ...pdfHeaders, "Content-Range": "bytes 0-3/" + fixture.length } });
	};
	const ranges = mock.init.range;
	ranges.requestDataRange(0, 4);
	ranges.requestDataRange(4, 8);
	await entered.promise;
	h.context.closePreview();
	ranges.requestDataRange(8, 12);
	await new Promise(resolve => setImmediate(resolve));
	assert.equal(requests, 1);
	assert.equal(cancelled, 1);
	assert.equal(body.locked, false);
	assert.equal(mock.destroys, 1);
	assert.equal(h.active(), null);
	assert.equal(h.elements.get("preview-error").hidden, true);
});

test("teardown timeout is recoverable but cannot grant a second document slot", async () => {
	const h = ui(), first = library(), last = library(), release = deferred();
	let timer;
	h.context.setTimeout = (callback, ms) => { assert.equal(ms, 5000); timer = callback; };
	h.context.clearTimeout = () => { timer = null; };
	first.task.destroy = () => release.promise;
	h.context.getPDFJS = async () => first.lib;
	await h.context.openPreview(pdfFile("a"));
	h.context.getPDFJS = async () => last.lib;
	const waiting = h.context.openPreview(pdfFile("b"));
	timer();
	await waiting;
	assert.equal(h.active().state, "error");
	assert.equal(last.calls, 0);
	assert.match(h.elements.get("preview-error").textContent, /previous PDF/);
	h.context.closePreview();
	assert.equal(h.active(), null);
	release.resolve();
	await drainPDF(h.context);
	await h.context.openPreview(pdfFile("b"));
	assert.equal(h.active().state, "ready");
	assert.equal(last.calls, 1);
	h.context.closePreview();
});

test("failed destruction blocks a new parser, including on repeated open", async () => {
	const h = ui(), mock = library();
	mock.task.destroy = async () => { throw new Error("worker unavailable"); };
	h.context.getPDFJS = async () => mock.lib;
	await h.context.openPreview(pdfFile("a"));
	for (const id of ["b", "b"]) {
		await h.context.openPreview(pdfFile(id));
		assert.equal(h.active().state, "error");
		assert.equal(mock.calls, 1);
	}
	h.context.closePreview();
});

test("session changes during PDF import prevent even the initial range", async () => {
	const h = ui(), importing = deferred(), mock = library();
	let requests = 0;
	h.context.getPDFJS = () => importing.promise;
	h.context.fetchWithAuth = async () => { requests++; };
	const pending = h.context.openPreview(pdfFile("a"));
	h.session({ epoch: "two", access: "new" });
	importing.resolve(mock.lib);
	await pending;
	assert.equal(h.active(), null);
	assert.equal(requests, 0);
	assert.equal(mock.calls, 0);
});

test("initial PDF fit measures both paddings once and preserves sub-25% zoom across pages", async () => {
	const h = ui(), fake = library();
	const scroll = { clientWidth: 296 };
	h.elements.set("pdf-scroll", scroll);
	h.context.getComputedStyle = element => {
		assert.equal(element, scroll);
		return { paddingLeft: "8px", paddingRight: "12px" };
	};
	let draws = 0;
	fake.doc.getPage = async () => ({
		getViewport: ({ scale }) => ({ width: 2400 * scale, height: 900 * scale }),
		render: () => { draws++; return { promise: Promise.resolve(), cancel() {} }; },
	});
	h.context.getPDFJS = async () => fake.lib;
	await h.context.startPDF({ id: "wide", size: fixture.length });
	assert.equal(h.active().state, "ready");
	assert.equal(h.canvas.style.width, "276px");
	assert.equal(h.active().adapter.scale, 276 / 2400);
	assert.equal(draws, 1);
	await h.context.goToPDFPage(1);
	assert.equal(h.canvas.style.width, "276px");
	await h.context.changePDFZoom(1.2);
	const chosen = h.active().adapter.scale;
	assert.equal(chosen, (276 / 2400) * 1.2);
	scroll.clientWidth = 480;
	await h.context.goToPDFPage(-1);
	assert.equal(h.active().adapter.scale, chosen);
	await h.context.changePDFZoom(1 / 1.2);
	assert.equal(h.canvas.style.width, "276px");
	assert.equal(draws, 5);
	h.context.closePreview();
	await drainPDF(h.context);
	assert.equal(fake.destroys, 1);
});

test("initial PDF fit rejects invalid page widths without allocating a canvas", async () => {
	for (const width of [NaN, Infinity, 0, -1]) {
		const h = ui(), fake = library();
		h.elements.set("pdf-scroll", { clientWidth: 300 });
		h.context.getComputedStyle = () => ({ paddingLeft: "8px", paddingRight: "8px" });
		fake.doc.getPage = async () => ({ getViewport: () => ({ width, height: 500 }) });
		h.context.getPDFJS = async () => fake.lib;
		await h.context.startPDF({ id: "invalid", size: fixture.length });
		assert.equal(h.active().state, "error");
		assert.match(h.elements.get("preview-error").textContent, /dimensions/);
		assert.equal(h.canvas.width, 0);
		assert.equal(fake.destroys, 1);
	}
});
