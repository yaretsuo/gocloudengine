"use strict";

// Text and coordinates stay local to the current query. Keep only the
// current page's boxes and bounded page numbers for the result index.
const PDFSearch = (() => {
	const maxPages = 2000;
	const maxMatches = 16384;
	const maxChars = 65536;
	const maxRuns = 4096;
	const maxQuery = 128;
	const textBudget = 4 * 1024 * 1024;

	function normalize(value) {
		return value.normalize("NFC").toLowerCase().replace(/\s+/gu, " ");
	}

	function indexItems(items, query) {
		let text = "";
		const runs = [];
		let incomplete = false;
		for (const item of items) {
			if (typeof item.str !== "string") { continue; }
			if (item.str.length > maxChars) { incomplete = true; break; }
			const value = normalize(item.str);
			if (text.length + value.length + 1 > maxChars || runs.length >= maxRuns) {
				incomplete = true;
				break;
			}
			const start = text.length;
			text += value;
			if (value) { runs.push({ start, end: text.length, item }); }
			if (item.hasEOL && !text.endsWith(" ")) { text += " "; }
		}
		const hits = [];
		if (!query) { return { hits, runs, incomplete }; }
		for (let i = text.indexOf(query); i !== -1; i = text.indexOf(query, i + query.length)) {
			if (hits.length >= maxMatches) { incomplete = true; break; }
			hits.push(i);
		}
		return { hits, runs, incomplete };
	}

	// Project each intersecting text run through the same page viewport
	// used for rendering. PDF text advances are in page coordinates.
	function boxes(index, query, match, viewport) {
		const start = index.hits[match];
		if (start === undefined) { return []; }
		const result = [];
		for (const run of index.runs) {
			if (run.end <= start || run.start >= start + query.length) { continue; }
			const { transform, width, height, dir } = run.item;
			if (!run.item.transform || !Number.isFinite(width) || !Number.isFinite(height)) { continue; }
			const [a, b, c, d, x, y] = transform;
			const length = Math.hypot(a, b), vertical = Math.hypot(c, d);
			if (!length || !vertical) { continue; }
			const size = run.end - run.start;
			let from = Math.max(0, start - run.start) / size;
			let to = Math.min(size, start + query.length - run.start) / size;
			if (dir === "rtl") { [from, to] = [1 - to, 1 - from]; }
			const point = (fraction, rise) => viewport.convertToViewportPoint(
				x + fraction * width * a / length + rise * height * c / vertical,
				y + fraction * width * b / length + rise * height * d / vertical);
			const points = [point(from, -.2), point(to, -.2), point(from, .8), point(to, .8)];
			const xs = points.map(p => p[0]), ys = points.map(p => p[1]);
			const left = Math.max(0, Math.min(...xs)), top = Math.max(0, Math.min(...ys));
			const right = Math.min(viewport.width, Math.max(...xs)), bottom = Math.min(viewport.height, Math.max(...ys));
			if (right > left && bottom > top) { result.push({ left, top, width: right - left, height: bottom - top }); }
		}
		return result;
	}

	async function extract(page, query, signal) {
		const reader = page.streamTextContent().getReader();
		const cancel = () => { void reader.cancel(new Error("PDF text extraction cancelled")).catch(() => {}); };
		signal.addEventListener("abort", cancel, { once: true });
		const items = [];
		let bytes = 0;
		try {
			while (true) {
				checkAbort(signal);
				const chunk = await awaitAbortable(reader.read(), signal);
				if (chunk.done) { break; }
				for (const item of chunk.value.items) {
					if (typeof item.str !== "string") { continue; }
					// Count UTF-16 text and reserve headroom for normalization,
					// numeric geometry, run entries and the transient hit list.
					bytes += item.str.length * 8 + 192;
					if (bytes > textBudget / 2 || items.length >= maxRuns) {
						cancel();
						return { ...indexItems(items, query), incomplete: true };
					}
					items.push({ str: item.str, hasEOL: item.hasEOL, transform: item.transform,
						width: item.width, height: item.height, dir: item.dir });
				}
			}
			return indexItems(items, query);
		} finally {
			signal.removeEventListener("abort", cancel);
			reader.releaseLock();
		}
	}

	class Search {
		constructor(pdf) {
			this.pdf = pdf;
			this.input = document.getElementById("pdf-query");
			this.status = document.getElementById("pdf-results");
			this.previous = document.getElementById("pdf-match-prev");
			this.next = document.getElementById("pdf-match-next");
			this.layer = document.getElementById("pdf-highlights");
			this.input.maxLength = maxQuery;
			const { signal } = pdf;
			this.input.addEventListener("input", () => this.start(), { signal });
			this.input.addEventListener("keydown", event => {
				if (event.key === "Enter" && !event.isComposing) {
					event.preventDefault();
					this.move(event.shiftKey ? -1 : 1);
				}
			}, { signal });
			this.previous.addEventListener("click", () => this.move(-1), { signal });
			this.next.addEventListener("click", () => this.move(1), { signal });
			signal.addEventListener("abort", () => this.clear(), { once: true });
			this.clear();
		}

		resetHighlight() {
			this.highlightJob?.abort();
			this.highlightJob = null;
			this.pageIndex = null;
			this.layer.replaceChildren();
		}

		clear(resetInput = true) {
			this.job?.abort();
			this.job = null;
			clearTimeout(this.timer);
			if (resetInput) { this.input.value = ""; }
			this.matches = [];
			this.query = "";
			this.index = -1;
			this.status.textContent = "";
			this.previous.disabled = this.next.disabled = true;
			this.resetHighlight();
		}

		start() {
			const raw = this.input.value;
			this.clear(false);
			const query = normalize(raw.trim());
			if (!query) { return; }
			if (query.length > maxQuery) { this.status.textContent = "Query too long"; return; }
			this.job = new AbortController();
			this.status.textContent = "Searching…";
			const { signal } = this.job;
			this.timer = setTimeout(() => this.scan(query, signal), 180);
		}

		valid(signal) {
			return !signal.aborted && this.pdf.current();
		}

		async scan(query, signal) {
			const { doc } = this.pdf;
			let incomplete = doc.numPages > maxPages;
			try {
				for (let n = 1; n <= Math.min(doc.numPages, maxPages); n++) {
					if (!this.valid(signal)) { return; }
					const page = await awaitAbortable(doc.getPage(n), signal);
					if (!this.valid(signal)) { return; }
					const index = await extract(page, query, signal);
					if (!this.valid(signal)) { return; }
					incomplete ||= index.incomplete;
					const remaining = maxMatches - this.matches.length;
					for (let i = 0; i < Math.min(remaining, index.hits.length); i++) {
						this.matches.push({ page: n, match: i });
					}
					if (this.matches.length >= maxMatches) { incomplete = true; break; }
					if (n % 8 === 0) { await new Promise(resolve => setTimeout(resolve, 0)); }
				}
				if (!this.valid(signal)) { return; }
				this.query = query;
				this.incomplete = incomplete;
				if (!this.matches.length) {
					this.status.textContent = incomplete ? "Incomplete search · no matches found" : "No results";
					return;
				}
				this.previous.disabled = this.next.disabled = false;
				const first = this.matches.findIndex(hit => hit.page >= this.pdf.pageNumber);
				this.select(Math.max(0, first));
			} catch {
				if (this.valid(signal)) { this.status.textContent = "Search incomplete"; }
			}
		}

		move(direction) {
			if (this.index < 0) { return; }
			this.select((this.index + direction + this.matches.length) % this.matches.length);
		}

		select(index) {
			this.index = index;
			const hit = this.matches[index];
			this.status.textContent = (index + 1) + " / " + this.matches.length + (this.incomplete ? " · partial" : "");
			this.layer.replaceChildren();
			if (hit.page !== this.pdf.pageNumber) { this.pdf.go(hit.page); }
			else { this.highlight(); }
		}

		async highlight() {
			const hit = this.matches[this.index];
			this.layer.replaceChildren();
			if (!hit || hit.page !== this.pdf.pageNumber || !this.pdf.viewport || this.pdf.published !== this.pdf.renderId) { return; }
			const { viewport, pageNumber, renderId } = this.pdf;
			this.highlightJob?.abort();
			this.highlightJob = new AbortController();
			const { signal } = this.highlightJob;
			try {
				if (this.pageIndex?.number !== pageNumber) {
					const page = await awaitAbortable(this.pdf.doc.getPage(pageNumber), signal);
					if (!this.valid(signal)) { return; }
					const index = await extract(page, this.query, signal);
					if (!this.valid(signal) || this.pdf.renderId !== renderId || this.matches[this.index] !== hit) { return; }
					this.pageIndex = { number: pageNumber, index };
				}
				const regions = boxes(this.pageIndex.index, this.query, hit.match, viewport);
				for (const region of regions) {
					const mark = document.createElement("span");
					for (const [key, value] of Object.entries(region)) { mark.style[key] = value + "px"; }
					this.layer.append(mark);
				}
				this.layer.firstElementChild?.scrollIntoView({ block: "nearest", inline: "nearest" });
			} catch {
				if (this.valid(signal) && this.pdf.renderId === renderId && this.matches[this.index] === hit) {
					this.status.textContent = "Highlight unavailable";
				}
			}
		}
	}

	return { Search, indexItems, boxes, normalize, extract, textBudget };
})();
