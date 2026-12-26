// PDF.js 6.5.438 may reject a pending parser continuation after Terminate.
// On PDF.js upgrades, recheck the document protocol and throw site in both
// browsers. Unknown stacks must stay visible. Never acknowledge teardown here.
// Re-export for PDF.js' main-thread fallback without adding window listeners.
export * from "/static/vendor/pdfjs/pdf.worker.min.mjs";

if (typeof WorkerGlobalScope !== "undefined" && self instanceof WorkerGlobalScope) {
	const site = self.location.origin + "/static/vendor/pdfjs/pdf.worker.min.mjs:27:1005970";
	let docId = null;
	let terminating = false;
	self.addEventListener("message", event => {
		const m = event.data;
		if (!event.isTrusted || m?.stream || m?.callback || !Number.isSafeInteger(m?.callbackId) || m.callbackId < 1) { return; }
		if (docId === null && m.action === "GetDocRequest" && m.sourceName === "main" && m.targetName === "worker" &&
			m.data?.apiVersion === "6.5.438" && typeof m.data.docId === "string" && /^d[0-9]+$/.test(m.data.docId)) {
			docId = m.data.docId;
		} else if (docId && m.action === "Terminate" && m.sourceName === docId &&
			m.targetName === docId + "_worker" && m.data === null) {
			terminating = true;
		}
	});
	self.addEventListener("unhandledrejection", event => {
		const error = event.reason;
		if (!terminating || !event.isTrusted || !(error instanceof Error) ||
			error.message !== "Worker was terminated" || typeof error.stack !== "string") { return; }
		const [first, second] = error.stack.split("\n", 2);
		if ((first === "Error: Worker was terminated" && second === "    at ensureNotTerminated (" + site + ")") ||
			first === "ensureNotTerminated@" + site) {
			event.preventDefault();
		}
	});
}
