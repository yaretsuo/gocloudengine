// Minimum DOM for the shipped preview lifecycle. Image events are driven by
// the tests; real decoding, modal focus and rendering are covered in browsers.
module.exports = function previewFixture(context) {
	const elements = new Map();
	const get = context.document.getElementById;
	context.document.getElementById = id => elements.get(id) ?? get?.(id);
	context.document.querySelector = () => null;
	context.document.body = { ...context.document.body, classList: { add() {}, remove() {} } };
	context.fileSize = file => ({ text: String(file.size), exact: String(file.size) });
	for (const id of ["preview-modal", "preview-close", "preview-panel", "preview-facts", "preview-full-name", "preview-info", "preview-download", "pdf-download", "preview-file-name",
		"preview-title", "preview-meta", "preview-details", "preview-error", "preview-pdf-wrap", "preview-spinner",
		"pdf-page-info", "pdf-zoom-info", "pdf-prev", "pdf-next"]) {
		elements.set(id, { hidden: true, textContent: "", focus() {} });
	}
	elements.get("preview-info").setAttribute = function(key, value) { this[key] = value; };
	const attributes = new Map();
	Object.assign(elements.get("preview-modal"), {
		attributes, showModal() { this.open = true; }, close() { this.open = false; },
		setAttribute(key, value) { attributes.set(key, value); }, removeAttribute(key) { attributes.delete(key); },
	});
	function node(id) {
		return {
			width: 0, height: 0, hidden: true, style: {},
			getContext: () => ({ setTransform() {}, clearRect() {} }),
			cloneNode: () => node(id), replaceWith: next => elements.set(id, next),
			removeAttribute(key) { delete this[key]; },
		};
	}
	for (const id of ["pdf-canvas", "preview-image"]) { elements.set(id, node(id)); }
	return elements;
};
