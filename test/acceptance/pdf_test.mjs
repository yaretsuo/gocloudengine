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
		Uint8Array, AbortController, Blob, DOMException,
	});
	vm.runInContext(app, context);
    context.fetchWithAuth = async () => new Response(fixture,{status:206,headers:{"Content-Range":`bytes 0-${fixture.length-1}/${fixture.length}`,"Content-Length":String(fixture.length)}});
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
		lib: { PDFDataRangeTransport: class { constructor(length,initialData) {this.length=length;this.initialData=initialData;} }, getDocument(args) { calls++; init = args; options.entered?.resolve(); return task; } },
		get calls() { return calls; }, get destroys() { return destroys; }, get init() { return init; },
	};
}

test("app keeps the task after load, uses HiDPI transform, navigates/zooms and destroys once", async () => {
	const { context, canvas, elements } = ui();
	const fake = library();
	context.getPDFJS = async () => fake.lib;
	await context.loadPDF({id:"fixture",size:fixture.length}, new AbortController());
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
	context.clearPDFViewer();
	context.clearPDFViewer();
	assert.equal(fake.destroys, 1);
	assert.equal(canvas.width, 0);
});

test("abort during module loading never starts document parsing", async () => {
	const { context } = ui();
	const importing = deferred(), fake = library(), controller = new AbortController();
	context.getPDFJS = () => importing.promise;
	const pending = context.loadPDF({id:"fixture",size:fixture.length}, controller);
	controller.abort();
	importing.resolve(fake.lib);
	await pending;
	assert.equal(fake.calls, 0);
});

test("closing while parsing cannot resurrect the document or leak the task", {timeout:1000}, async () => {
	const { context, elements } = ui();
	const parsing = deferred(), entered = deferred(), controller = new AbortController();
	const fake = library({ promise: parsing.promise, entered });
	context.getPDFJS = async () => fake.lib;
	const pending = context.loadPDF({id:"fixture",size:fixture.length}, controller);
	await entered.promise;
	controller.abort();
	context.clearPDFViewer();
	await pending;
	parsing.resolve(fake.doc); // Late completion must not be required for cancel.
	await Promise.resolve();
	assert.equal(fake.destroys, 1);
	assert.equal(elements.get("preview-pdf-wrap").hidden, true);
	assert.equal(vm.runInContext("pdfDoc===null && pdfLoadingTask===null", context), true);
});

test("cancel while first PDF page is pending settles without worker completion", {timeout:1000}, async () => {
    const {context}=ui(), page=deferred(), entered=deferred(), mock=library(), controller=new AbortController();
    mock.doc.getPage=()=>{entered.resolve();return page.promise;};
    context.getPDFJS=async()=>mock.lib;
    const pending=context.loadPDF({id:'fixture',size:fixture.length},controller);
    await entered.promise;
    controller.abort();
    await pending;
    assert.equal(mock.destroys,1);
    assert.equal(vm.runInContext('pdfDoc===null && pdfLoadingTask===null',context),true);
});

test("failed document loading releases its task", async () => {
	const { context } = ui();
	const parsing = deferred(), fake = library({ promise: parsing.promise });
	context.getPDFJS = async () => fake.lib;
	const pending = context.loadPDF({id:"fixture",size:fixture.length}, new AbortController());
	parsing.reject(new Error("invalid PDF"));
	await assert.rejects(pending, /invalid PDF/);
	assert.equal(fake.destroys, 1);
});

test("oversized PDF canvas is rejected before allocation", async () => {
    const h=ui(), mock=library();
    mock.doc.getPage=async()=>({getViewport:()=>({width:50000,height:50000}),render(){throw Error('must not render');}});
    h.context.getPDFJS=async()=>mock.lib;
    await assert.rejects(h.context.loadPDF({id:'fixture',size:fixture.length},new AbortController()),/pixel limit/);
    assert.equal(h.canvas.width,0);
    assert.equal(h.canvas.height,0);
    assert.equal(mock.destroys,1);
    assert.equal(vm.runInContext('pdfDoc===null && pdfLoadingTask===null',h.context),true);
    h.context.clearPDFViewer();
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
        return new Response(bytes.subarray(begin,end+1),{status:206,headers:{
            'Content-Range':`bytes ${begin}-${end}/${bytes.length}`,
            'Content-Length':String(end-begin+1),
        }});
    };
    try{
        await context.loadPDF({id:'fixture',size:bytes.length},new AbortController());
        assert.equal(vm.runInContext('pdfDoc.numPages',context),2);
        assert.ok(requests.length>1,'must exercise range callbacks after first chunk');
        assert.ok(requests.some(([begin])=>begin>0));
    }finally{
        const task=vm.runInContext('pdfLoadingTask',context);
        if(task){await task.destroy();}
        context.clearPDFViewer();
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
    context.renderPDFPage=async()=>{
        const doc=vm.runInContext('pdfDoc',context);
        assert.ok((await (await doc.getPage(1)).getOperatorList()).fnArray.length>0);
    };
    context.fetchWithAuth=async(_url,options)=>{
        const [,begin,end]=options.headers.Range.match(/^bytes=(\d+)-(\d+)$/).map(Number);
        assert.ok(end-begin+1<=64*1024); chunks++;
        return new Response(bytes.subarray(begin,end+1),{status:206,headers:{
            'Content-Range':`bytes ${begin}-${end}/${bytes.length}`, 'Content-Length':String(end-begin+1),
        }});
    };
    try{
        await context.loadPDF({id:'fixture',size:bytes.length},new AbortController());
        assert.ok(chunks>32,'must retrieve actual large content stream, not only the xref');
        assert.ok(largestRange>1024*1024,'regression must exercise a coalesced range beyond the old 1 MiB cap');
        assert.ok(largestRange<=32*1024*1024);
    } finally {
        const task=vm.runInContext('pdfLoadingTask',context);
        if(task){await task.destroy();}
        context.clearPDFViewer();
    }
});
