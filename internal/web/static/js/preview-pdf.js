"use strict";

const PDFViewer = (() => {
	const Mi = 1024 * 1024;
	const element = name => document.getElementById("pdf-" + name);
	// On a scratch allocation failure leave room for a 6 MP scan and
	// its successive half-size copies, even with a full sidebar.
	const policy = constrained => constrained ?
		{ maxPage: 6 * Mi, total: 8 * Mi, thumbs: 6, dpr: 1.5, thumbDpr: 1, sidebarFallback: 128 * 1024 } :
		{ maxPage: 12 * Mi, total: 16 * Mi, thumbs: 12, dpr: 2, thumbDpr: 1.5, sidebarFallback: 7 * Mi };

	function pageNumber(value, total) {
		const n = Number(value);
		return /^\d+$/.test(value) && Number.isSafeInteger(n) && n > 0 && n <= total ? n : null;
	}

	function scaleFor(base, mode, scale, width, height) {
		if (![base.width, base.height].every(n => Number.isFinite(n) && n > 0)) {
			throw new PreviewDisplayError("Invalid PDF page dimensions.");
		}
		if (mode === "manual") { return scale; }
		if (!(width > 0 && height > 0)) { throw new PreviewDisplayError("PDF preview has no available space."); }
		return Math.min(3, width / base.width, mode === "page" ? height / base.height : Infinity);
	}

	function allocation(viewport, limit, dpr) {
		const width = Math.floor(viewport.width * dpr), height = Math.floor(viewport.height * dpr);
		if (![width, height].every(n => Number.isSafeInteger(n) && n > 0 && n <= 16384) || width > limit / height) {
			throw new PreviewDisplayError("PDF page exceeds the preview pixel limit");
		}
		return { width, height };
	}

	function clearCanvas(canvas) {
		canvas.width = canvas.height = 0;
		canvas.style.width = canvas.style.height = "";
	}

	function dimensions(scroll) {
		if (!scroll) { return { width: Infinity, height: Infinity }; }
		const css = getComputedStyle(scroll);
		const padding = key => parseFloat(css[key]) || 0;
		return {
			width: scroll.clientWidth - padding("paddingLeft") - padding("paddingRight"),
			height: (scroll.clientHeight ?? Infinity) - padding("paddingTop") - padding("paddingBottom"),
		};
	}

	// At most one active operation, one replaceable main request and one
	// replaceable thumbnail window. Cancellation always settles before reuse.
	class Scheduler {
		constructor() {
			this.main = this.thumb = this.active = null;
			this.closed = false;
		}

		request(main, run) {
			const key = main ? "main" : "thumb";
			this[key]?.resolve();
			if (this.active && (main || !this.active.main)) { this.active.controller.abort(); }
			return new Promise((resolve, reject) => {
				if (this.closed) { resolve(); return; }
				this[key] = { main, run, resolve, reject, controller: new AbortController() };
				void this.pump();
			});
		}

		async pump() {
			if (this.active) { return; }
			while (!this.closed && (this.main || this.thumb)) {
				const job = this.active = this.main || this.thumb;
				if (job.main) { this.main = null; }
				else { this.thumb = null; }
				try {
					await job.run(job.controller.signal);
					job.resolve();
				} catch (error) {
					if (job.controller.signal.aborted) { job.resolve(); }
					else { job.reject(error); }
				} finally { this.active = null; }
			}
		}

		cancelThumbnails() {
			if (this.active && !this.active.main) { this.active.controller.abort(); }
			this.thumb?.resolve();
			this.thumb = null;
		}

		stop() {
			this.closed = true;
			this.active?.controller.abort();
			this.main?.resolve();
			this.thumb?.resolve();
			this.main = this.thumb = null;
		}
	}

	class Thumbnails {
		constructor(pdf) {
			this.pdf = pdf;
			this.list = element("thumbs");
			this.track = element("track");
			this.rows = new Map();
			this.window = 0;
			this.list.addEventListener("scroll", () => this.update(), { signal: pdf.signal });
			this.list.addEventListener("click", event => {
				const button = event.target.closest("button[data-page]");
				if (!button || !pdf.current()) { return; }
				if (pdf.compact()) { pdf.showSidebar(false); element("sidebar-toggle").focus(); }
				pdf.go(Number(button.dataset.page));
			}, { signal: pdf.signal });
		}

		clear() {
			this.pdf.scheduler.cancelThumbnails();
			for (const { canvas } of this.rows.values()) { clearCanvas(canvas); }
			this.track.replaceChildren();
			this.track.style.height = "";
			this.rows.clear();
			this.window++;
		}

		reveal() {
			if (this.pdf.sidebar.hidden) { return; }
			// Establish the scroll range before jumping into a newly opened list.
			this.track.style.height = this.pdf.doc.numPages * this.step + "px";
			const top = (this.pdf.pageNumber - 1) * this.step;
			if (top < this.list.scrollTop || top + this.step > this.list.scrollTop + this.list.clientHeight) {
				this.list.scrollTop = Math.max(0, top - (this.list.clientHeight - this.step) / 2);
			}
			this.update();
		}

		get step() { return this.pdf.compact() ? 128 : 162; }

		update() {
			const pdf = this.pdf;
			if (!pdf.current() || pdf.sidebar.hidden) { return; }
			const total = pdf.doc.numPages, count = Math.min(total, pdf.budget.thumbs);
			const step = this.step;
			const start = Math.max(1, Math.min(total - count + 1, Math.floor(this.list.scrollTop / step)));
			this.track.style.height = total * step + "px";
			for (const [n, row] of this.rows) {
				if (n < start || n >= start + count) {
					clearCanvas(row.canvas);
					row.button.remove();
					this.rows.delete(n);
				}
			}
			const missing = [];
			for (let n = start; n < start + count; n++) {
				let row = this.rows.get(n);
				if (!row) {
					const button = document.createElement("button");
					button.type = "button";
					button.dataset.page = String(n);
					button.setAttribute("aria-label", "Page " + n);
					const canvas = document.createElement("canvas");
					clearCanvas(canvas);
					const label = document.createElement("span");
					label.textContent = String(n);
					button.append(canvas, label);
					this.track.append(button);
					row = { button, canvas, ready: false };
					this.rows.set(n, row);
				}
				row.button.style.top = (n - 1) * step + "px";
				row.button.style.height = step - 10 + "px";
				row.button.setAttribute("aria-current", n === pdf.pageNumber ? "page" : "false");
				if (!row.ready) { missing.push(n); }
			}
			const order = missing.sort((a, b) => Math.abs(a - pdf.pageNumber) - Math.abs(b - pdf.pageNumber));
			if (!order.length) { return; }
			const version = ++this.window;
			void pdf.scheduler.request(false, async signal => {
				for (const n of order) {
					if (!pdf.current() || signal.aborted || this.window !== version) { return; }
					const row = this.rows.get(n);
					if (!row || row.ready) { continue; }
					try {
						const page = await awaitAbortable(pdf.doc.getPage(n), pdf.signal);
						if (signal.aborted || !pdf.current() || this.rows.get(n) !== row) { return; }
						const base = page.getViewport({ scale: 1 });
						const scale = Math.min(144 / base.width, (step - 22) / base.height);
						const viewport = page.getViewport({ scale });
						await pdf.paint(page, row.canvas, viewport, signal, true);
						if (signal.aborted || !pdf.current() || this.rows.get(n) !== row) { return; }
						row.ready = true;
						if (n === 1 && !pdf.protectedDocument && typeof thumbnailObserver !== "undefined") {
							thumbnailObserver?.rememberPDF(pdf.view.file, pdf.view.epoch, pdf.signal, row.canvas);
						}
						if (n !== pdf.pageNumber) { page.cleanup?.(); }
					} catch (error) {
						clearCanvas(row.canvas);
						if (signal.aborted || !pdf.current()) { return; }
						// Scanned pages can need more scratch space to downsample
						// a thumbnail than to paint the full page. Rebalance once.
						if (error instanceof CanvasLimit && !pdf.sidebarLimit) {
							pdf.sidebarLimit = pdf.budget.sidebarFallback;
							void pdf.draw();
							return;
						}
						row.button.dataset.unavailable = "true";
						row.ready = true;
					}
				}
			});
		}
	}

	// PDF.js uses this factory for its display-side scratch surfaces. Track
	// each backing store until destroy, including resets and cancelled draws.
	function canvasFactory(pdf) {
		return class {
			getNoAlphaContext(canvas) {
				return canvas.getContext("2d", { alpha: false, willReadFrequently: true });
			}

			create(width, height) {
				const canvas = document.createElement("canvas");
				clearCanvas(canvas);
				this.reset({ canvas }, width, height);
				return { canvas, context: canvas.getContext("2d", { willReadFrequently: true }) };
			}

			reset({ canvas }, width, height) {
				if (!pdf.current()) { throw abortError(); }
				clearCanvas(canvas);
				pdf.scratch.add(canvas);
				pdf.allocate(canvas, width, height, pdf.budget.total);
			}

			destroy(pair) {
				if (!pair.canvas) { return; }
				clearCanvas(pair.canvas);
				pdf.scratch.delete(pair.canvas);
				pair.canvas = pair.context = null;
			}
		};
	}

	class CanvasLimit extends Error {
		constructor(remaining) {
			super("Insufficient canvas budget");
			this.remaining = remaining;
		}
	}

	// Both the interactive viewer and a first-page card render use the
	// same factory and account for every live canvas in their single slot.
	class Surfaces {
		constructor(canvas, constrained) {
			this.canvas = canvas;
			this.scratch = new Set();
			this.budget = policy(constrained);
		}

		clearScratch() {
			for (const canvas of this.scratch) { clearCanvas(canvas); }
			this.scratch.clear();
		}

		allocate(canvas, width, height, limit) {
			allocation({ width, height }, limit, 1);
			const main = this.canvas.width * this.canvas.height;
			let used = main;
			for (const row of this.thumbs?.rows.values() || []) { used += row.canvas.width * row.canvas.height; }
			for (const temp of this.scratch) { used += temp.width * temp.height; }
			const remaining = this.budget.total - used - width * height;
			if (remaining < 0) { throw new CanvasLimit(main + remaining); }
			canvas.width = width;
			canvas.height = height;
		}

		async paint(page, canvas, viewport, signal, thumb) {
			// Zoom and search use CSS coordinates. Only the backing store
			// density changes when high DPI or a scan needs more space.
			const limit = thumb ? 128 * 1024 : this.sidebarLimit || this.budget.maxPage;
			const { width, height } = viewport;
			if (width > 16384 || height > 16384) { throw new PreviewDisplayError("PDF page exceeds the preview pixel limit"); }
			// Reuse a successful density ceiling when zooming the same scan.
			const pixels = !thumb && page === this.limitedPage ? Math.min(limit, this.pagePixels) : limit;
			let dpr = Math.min(window.devicePixelRatio || 1, thumb ? this.budget.thumbDpr : this.budget.dpr,
				16384 / width, 16384 / height, Math.sqrt(pixels / width / height));
			for (let attempt = 0; ; attempt++) {
				checkAbort(signal);
				try {
					await this.drawCanvas(page, canvas, viewport, signal, limit, dpr);
					if (attempt && !this.sidebarLimit && canvas.width * canvas.height >= Mi) {
						this.limitedPage = page;
						this.pagePixels = canvas.width * canvas.height;
					}
					return;
				} catch (error) {
					if (thumb || !(error instanceof CanvasLimit)) { throw error; }
					if (attempt >= 3) { throw new PreviewDisplayError("This page is too complex to preview."); }
					// Leave room for the allocation that failed. A transparency
					// layer may itself scale with the output, so bound the retry.
					const ratio = Math.sqrt(error.remaining / canvas.width / canvas.height);
					dpr *= ratio > 0 ? Math.min(.95, ratio * .99) : .65;
				} finally {
					// A cancelled or failed PDF.js render can leave scratch
					// surfaces behind, including full-resolution scanned pages.
					this.clearScratch();
				}
			}
		}

		async drawCanvas(page, canvas, viewport, signal, limit, dpr) {
			const { width, height } = allocation(viewport, limit, dpr);
			clearCanvas(canvas);
			this.allocate(canvas, width, height, limit);
			canvas.style.width = Math.floor(viewport.width) + "px";
			canvas.style.height = Math.floor(viewport.height) + "px";
			const ctx = canvas.getContext("2d");
			if (!ctx) { throw new PreviewDisplayError("Canvas is not supported in this browser."); }
			ctx.setTransform(1, 0, 0, 1, 0, 0);
			ctx.clearRect(0, 0, width, height);
			const task = page.render({ canvas, viewport, transform: [dpr, 0, 0, dpr, 0, 0] });
			this.renderTask = task;
			const cancel = () => task.cancel();
			signal.addEventListener("abort", cancel, { once: true });
			try { await awaitAbortable(task.promise, signal); }
			finally {
				signal.removeEventListener("abort", cancel);
				if (this.renderTask === task) { this.renderTask = null; }
			}
		}
	}

	class Viewer extends Surfaces {
		constructor(view) {
			super(element("canvas"), imageBudgetConstrained());
			this.kind = "pdf";
			this.view = view;
			this.signal = view.controller.signal;
			this.scroll = element("scroll");
			this.sidebar = element("sidebar");
			this.pdfLoadingTask = this.doc = this.renderTask = null;
			this.renderId = this.rotation = 0;
			this.pageNumber = this.scale = 1;
			this.minScale = .25;
			this.mode = "width";
			this.scheduler = new Scheduler();
			this.signal.addEventListener("abort", () => this.dispose(), { once: true });
		}

		current() { return canUsePreview(this.view); }
		compact() { return window.innerWidth <= 760 || window.innerHeight <= 480; }

		dispose() {
			this.scheduler.stop();
			this.clearScratch();
			this.observer?.disconnect();
			this.thumbs?.clear();
			this.viewport = null;
			this.page = this.limitedPage = null;
			this.renderTask = null;
			this.doc = null;
			clearCanvas(this.canvas);
			this.canvas.style.visibility = "";
			this.canvas.replaceWith(this.canvas.cloneNode(false));
			this.hideChallenge();
			if (this.sidebar) {
				this.sidebar.hidden = element("find").hidden = true;
				document.querySelector(".pdf-content").inert = false;
				element("sidebar-toggle").setAttribute("aria-expanded", "false");
				element("search-toggle").setAttribute("aria-expanded", "false");
				element("page").value = "";
				element("total").textContent = "";
				element("page").removeAttribute("aria-invalid");
				element("highlights").replaceChildren();
				element("sheet").style.width = element("sheet").style.height = "";
				this.scroll.scrollTop = this.scroll.scrollLeft = 0;
			}
		}

		hideChallenge() {
			const form = element("challenge");
			if (!form) { return; }
			form.hidden = true;
			element("password").value = "";
			element("password-message").textContent = "";
			this.unlock = null;
		}

		challenge(callback, incorrect) {
			if (!this.current()) { return; }
			this.protectedDocument = true;
			this.unlock = callback;
			const form = element("challenge");
			const input = element("password");
			input.value = "";
			element("password-message").textContent = incorrect ? "Incorrect password. Try again." : "Enter the document password.";
			document.getElementById("preview-spinner").hidden = true;
			form.hidden = false;
			input.focus({ preventScroll: true });
		}

		bindChallenge() {
			const form = element("challenge");
			if (!form) { return; }
			form.addEventListener("submit", event => {
				event.preventDefault();
				if (!this.current() || !this.unlock) { return; }
				const submit = this.unlock;
				const value = element("password").value;
				this.hideChallenge();
				document.getElementById("preview-spinner").hidden = false;
				document.getElementById("preview-close").focus({ preventScroll: true });
				submit(value);
			}, { signal: this.signal });
			element("password-cancel").addEventListener("click", dismissPreview, { signal: this.signal });
		}

		showSidebar(visible) {
			this.sidebar.hidden = !visible;
			if (visible && this.compact() && !element("find").hidden) { this.showSearch(false); }
			element("sidebar-toggle").setAttribute("aria-expanded", String(visible));
			this.syncSidebar();
			if (visible) { this.thumbs.reveal(); }
			else {
				this.thumbs.clear();
				if (this.sidebarLimit) {
					this.sidebarLimit = null;
					void this.draw();
				}
			}
		}

		syncSidebar() {
			const overlay = this.compact() && !this.sidebar.hidden;
			document.querySelector(".pdf-content").inert = overlay;
			if (overlay) { element("sidebar-close").focus({ preventScroll: true }); }
		}

		showSearch(visible) {
			if (visible && this.compact()) { this.showSidebar(false); }
			element("find").hidden = !visible;
			element("search-toggle").setAttribute("aria-expanded", String(visible));
			if (visible) { element("query").focus(); }
			else { this.search.clear(); element("search-toggle").focus(); }
		}

		controls() {
			const { signal } = this;
			const on = (name, fn) => element(name).addEventListener("click", fn, { signal });
			const input = element("page");
			const submit = () => {
				const page = pageNumber(input.value, this.doc.numPages);
				if (!page) { input.setAttribute("aria-invalid", "true"); return; }
				input.removeAttribute("aria-invalid");
				input.value = String(page);
				this.go(page);
			};
			input.addEventListener("keydown", event => {
				if (event.key === "Enter" && !event.isComposing) { event.preventDefault(); submit(); }
			}, { signal });
			input.addEventListener("change", submit, { signal });
			input.addEventListener("blur", () => {
				input.value = this.pageNumber;
				input.removeAttribute("aria-invalid");
			}, { signal });
			on("sidebar-toggle", () => this.showSidebar(this.sidebar.hidden));
			on("sidebar-close", () => { this.showSidebar(false); element("sidebar-toggle").focus(); });
			on("search-toggle", () => this.showSearch(element("find").hidden));
			on("search-close", () => this.showSearch(false));
			on("fit-page", () => this.fit("page"));
			on("fit-width", () => this.fit("width"));
			on("left", () => this.rotate(-90));
			on("right", () => this.rotate(90));
			on("fullscreen", () => imageControls.toggleFullscreen(this.view));
			element("fullscreen").hidden = !imageControls.fullscreenSupported();
			const shortcuts = {
				ArrowLeft: () => this.go(this.pageNumber - 1), ArrowRight: () => this.go(this.pageNumber + 1),
				PageUp: () => this.go(this.pageNumber - 1), PageDown: () => this.go(this.pageNumber + 1),
				Home: () => this.go(1), End: () => this.go(this.doc.numPages),
				"+": () => this.zoom(1.2), "=": () => this.zoom(1.2), "-": () => this.zoom(1 / 1.2),
				0: () => this.fit("page"), 1: () => this.fit("width"),
				r: () => this.rotate(90), R: () => this.rotate(-90),
				f: () => element("fullscreen").click(), i: togglePreviewInfo,
			};
			document.getElementById("preview-modal").addEventListener("keydown", event => {
				if (event.key === "Escape" && event.target === element("query") && !event.defaultPrevented &&
					!event.isComposing && event.keyCode !== 229 && !document.fullscreenElement) {
					event.preventDefault();
					dismissPreview();
					return;
				}
				if (event.defaultPrevented || event.isComposing || event.altKey || event.metaKey ||
					event.target.closest("input, textarea, select, [contenteditable]")) { return; }
				const action = event.ctrlKey ? (event.key === "f" && (() => this.showSearch(true))) :
					Object.hasOwn(shortcuts, event.key) && shortcuts[event.key];
				if (!action || !this.current()) { return; }
				event.preventDefault();
				action();
			}, { signal });
		}

		start() {
			if (!this.sidebar) { return; }
			this.mode = this.compact() ? "width" : "page";
			this.thumbs = new Thumbnails(this);
			this.search = new PDFSearch.Search(this);
			this.controls();
			this.lastCompact = this.compact();
			this.sidebar.hidden = this.lastCompact || this.doc.numPages === 1;
			element("sidebar-toggle").setAttribute("aria-expanded", String(!this.sidebar.hidden));
			element("search-toggle").hidden = element("sidebar-toggle").hidden = false;
			this.observer = new ResizeObserver(() => {
				if (!this.current()) { return; }
				const compact = this.compact();
				if (compact !== this.lastCompact) {
					this.lastCompact = compact;
					this.syncSidebar();
				}
				if (imageBudgetConstrained() && this.constrain()) { return; }
				if (!this.page) { return; }
				const { width, height } = dimensions(this.scroll);
				if (this.mode !== "manual" && (width !== this.width || height !== this.height)) {
					this.draw();
				} else if (!this.sidebar.hidden) { this.thumbs.update(); }
			});
			this.observer.observe(this.scroll);
		}

		constrain() {
			if (this.budget.dpr <= 1.5) { return false; }
			this.budget = policy(true);
			this.sidebarLimit = null;
			this.clearScratch();
			this.thumbs?.clear();
			if (this.doc) {
				this.scheduler.active?.controller.abort();
				clearCanvas(this.canvas);
				this.draw();
			}
			return true;
		}

		go(n) {
			if (!this.current() || !this.doc || !Number.isSafeInteger(n) || n < 1 || n > this.doc.numPages) { return; }
			if (this.pageNumber !== n) {
				this.pageNumber = n;
				if (this.scroll) { this.scroll.scrollTop = this.scroll.scrollLeft = 0; }
				return this.draw();
			}
			updatePDFControls(this);
		}

		fit(mode) {
			this.mode = mode;
			return this.draw();
		}

		zoom(factor) {
			const scale = Math.min(4, Math.max(this.minScale, this.scale * factor));
			if (!Number.isFinite(scale) || scale === this.scale) { return; }
			this.scale = scale;
			this.mode = "manual";
			return this.draw();
		}

		rotate(delta) {
			this.rotation = (this.rotation + delta + 360) % 360;
			return this.draw();
		}

		async draw() {
			try { await renderPDFPage(this.view); }
			catch (error) { failPreview(this.view, error); }
		}

		render() {
			const id = ++this.renderId;
			const n = this.pageNumber;
			this.canvas.style.visibility = "hidden";
			this.search?.resetHighlight();
			return this.scheduler.request(true, async signal => {
				const page = await awaitAbortable(this.doc.getPage(n), this.signal);
				if (signal.aborted || !this.current() || this.renderId !== id) { return; }
				const rotation = ((page.rotate || 0) + this.rotation) % 360;
				const base = page.getViewport({ scale: 1, rotation });
				const { width, height } = dimensions(this.scroll);
				this.width = width;
				this.height = height;
				this.scale = scaleFor(base, this.mode, this.scale, width, height);
				this.minScale = Math.min(.25, this.scale, this.minScale);
				const viewport = page.getViewport({ scale: this.scale, rotation });
				if (imageBudgetConstrained() && this.constrain()) { return; }
				await this.paint(page, this.canvas, viewport, signal, false);
				if (signal.aborted || !this.current() || this.renderId !== id) { return; }
				if (this.page && this.page !== page) { this.page.cleanup?.(); }
				if (this.limitedPage !== page) { this.limitedPage = null; }
				this.page = page;
				this.viewport = viewport;
				this.published = id;
				this.canvas.style.visibility = "";
				const sheet = element("sheet");
				if (sheet) {
					sheet.style.width = this.canvas.style.width;
					sheet.style.height = this.canvas.style.height;
				}
				updatePDFControls(this);
				if (n === 1 && !this.rotation && !this.protectedDocument && typeof thumbnailObserver !== "undefined") {
					thumbnailObserver?.rememberPDF(this.view.file, this.view.epoch, this.signal, this.canvas);
				}
				this.thumbs?.reveal();
				void this.search?.highlight();
			});
		}
	}

	return { Viewer, Surfaces, Scheduler, policy, allocation, pageNumber, scaleFor, canvasFactory };
})();
