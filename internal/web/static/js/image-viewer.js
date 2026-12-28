"use strict";

const ImageViewer = (() => {
	const clamp = (value, limit) => limit === 0 ? 0 : Math.min(limit, Math.max(-limit, value));
	const positive = value => Number.isFinite(value) && value > 0;
	const minScale = 0.1, maxScale = 8, step = 1.2;

	// Coordinates are CSS pixels relative to the viewport center. Natural
	// dimensions already include any orientation applied by the decoder.
	class Transform {
		constructor(width, height) {
			if (!positive(width) || !positive(height) || !Number.isSafeInteger(width) || !Number.isSafeInteger(height)) {
				throw new RangeError("Invalid image dimensions");
			}
			this.width = width;
			this.height = height;
			this.viewportWidth = this.viewportHeight = 0;
			this.rotation = this.x = this.y = 0;
			this.scale = 1;
			this.mode = "fit";
		}

		get rotatedWidth() { return this.rotation % 180 ? this.height : this.width; }
		get rotatedHeight() { return this.rotation % 180 ? this.width : this.height; }
		get limitX() { return Math.max(0, (this.rotatedWidth * this.scale - this.viewportWidth) / 2); }
		get limitY() { return Math.max(0, (this.rotatedHeight * this.scale - this.viewportHeight) / 2); }

		resize(width, height) {
			if (!positive(width) || !positive(height) || width < 1 || height < 1) { return; }
			this.viewportWidth = width;
			this.viewportHeight = height;
			if (this.mode === "fit") { this.reset("fit"); }
			else { this.pan(this.x, this.y); }
		}

		reset(mode) {
			this.mode = mode;
			this.x = this.y = 0;
			this.scale = mode === "actual" || !this.viewportWidth ? 1 :
				Math.min(1, this.viewportWidth / this.rotatedWidth, this.viewportHeight / this.rotatedHeight);
		}

		pan(x, y) {
			if (Number.isFinite(x)) { this.x = clamp(x, this.limitX); }
			if (Number.isFinite(y)) { this.y = clamp(y, this.limitY); }
		}

		zoom(factor, x = 0, y = 0, nextX = x, nextY = y) {
			if (!positive(factor) || ![x, y, nextX, nextY].every(Number.isFinite)) { return; }
			// A fit below 10% remains reachable and zooming out never enlarges it.
			const scale = Math.min(maxScale, Math.max(Math.min(minScale, this.scale), this.scale * factor));
			const ratio = scale / this.scale;
			if (scale !== this.scale) { this.mode = "manual"; }
			this.scale = scale;
			this.pan(nextX + (this.x - x) * ratio, nextY + (this.y - y) * ratio);
		}

		rotate(direction) {
			if (direction !== 1 && direction !== -1) { return; }
			this.rotation = (this.rotation + direction * 90 + 360) % 360;
			if (this.mode === "fit") { this.reset("fit"); }
			else { this.pan(-direction * this.y, direction * this.x); }
		}
	}

	function snapshot(entries, id, partial) {
		const candidates = [];
		const seen = new Set();
		for (const { kind, item, control } of entries) {
			if (kind !== "file" || !item.id || seen.has(item.id) ||
				!PreviewImage.supports(String(item.mime || "").toLowerCase())) { continue; }
			seen.add(item.id);
			candidates.push({ id: item.id, location: control?.dataset.fileLocation });
		}
		const index = candidates.findIndex(file => file.id === id);
		if (index < 0) { return null; }
		return { candidates, index, partial };
	}

	function adjacent(gallery, direction) {
		const index = gallery.index + direction;
		if (!gallery.candidates[index]) { return null; }
		return { ...gallery, index };
	}

	function position(gallery) {
		return (gallery.index + 1) + " / " + gallery.candidates.length + (gallery.partial ? " loaded" : "");
	}

	const shortcuts = {
		__proto__: null, arrowleft: "prev", arrowright: "next", "=": "in", "-": "out",
		0: "fit", 1: "actual", f: "fullscreen", i: "info",
	};

	function shortcut(event) {
		if (event.defaultPrevented || event.isComposing || event.ctrlKey || event.metaKey || event.altKey ||
			event.target.closest("input, textarea, select, [contenteditable], [role=textbox], [role=slider]")) { return; }
		const key = event.key.toLowerCase();
		if (key === "r") { return event.shiftKey ? "left" : "right"; }
		if (key === "+" || (event.shiftKey && key === "=")) { return "in"; }
		if (event.shiftKey) { return; }
		return shortcuts[key];
	}

	function gestures(surface, state, schedule, signal) {
		const pointers = new Map();
		let center;
		function point(event) {
			return { x: event.clientX - center.x, y: event.clientY - center.y };
		}
		function measure() {
			const rect = surface.getBoundingClientRect();
			center = { x: rect.left + rect.width / 2, y: rect.top + rect.height / 2 };
		}
		function pinch() {
			const [a, b] = pointers.values();
			return { x: (a.x + b.x) / 2, y: (a.y + b.y) / 2, distance: Math.hypot(a.x - b.x, a.y - b.y) };
		}
		function release(id) {
			if (!pointers.delete(id)) { return; }
			if (surface.hasPointerCapture(id)) { surface.releasePointerCapture(id); }
		}
		function cancel() {
			for (const id of pointers.keys()) { release(id); }
		}
		signal.addEventListener("abort", cancel, { once: true });
		surface.addEventListener("pointerdown", event => {
			if (event.button !== 0 || pointers.size >= 2 || pointers.has(event.pointerId)) { return; }
			if (!pointers.size) { measure(); }
			try { surface.setPointerCapture(event.pointerId); }
			catch { return; }
			pointers.set(event.pointerId, point(event));
		}, { signal });
		surface.addEventListener("pointermove", event => {
			const previous = pointers.get(event.pointerId);
			if (!previous) { return; }
			const next = point(event);
			if (pointers.size === 1) {
				state.pan(state.x + next.x - previous.x, state.y + next.y - previous.y);
				pointers.set(event.pointerId, next);
			} else {
				const before = pinch();
				pointers.set(event.pointerId, next);
				const after = pinch();
				const factor = before.distance > 0 && after.distance > 0 ? after.distance / before.distance : 1;
				state.zoom(factor, before.x, before.y, after.x, after.y);
			}
			schedule();
		}, { signal });
		for (const type of ["pointerup", "pointercancel", "lostpointercapture"]) {
			surface.addEventListener(type, event => release(event.pointerId), { signal });
		}
		surface.addEventListener("wheel", event => {
			if (!Number.isFinite(event.deltaY) || !event.deltaY) { return; }
			event.preventDefault();
			measure();
			const { x, y } = point(event);
			const delta = event.deltaY * [1, 16, state.viewportHeight][event.deltaMode];
			state.zoom(Math.exp(-clamp(delta, 300) / 300), x, y);
			schedule();
		}, { passive: false, signal });
		return cancel;
	}

	function mount(img, signal) {
		const state = new Transform(img.naturalWidth, img.naturalHeight);
		const surface = img.parentElement;
		const zoom = document.getElementById("image-zoom");
		const rotation = document.getElementById("image-rotation");
		const zoomIn = document.getElementById("image-in");
		const zoomOut = document.getElementById("image-out");
		const modes = ["fit", "actual"].map(mode => document.getElementById("image-" + mode));
		let lastMode;
		let frame = null;
		function paint() {
			frame = null;
			if (signal.aborted) { return; }
			img.style.transform = "translate(-50%, -50%) translate(" + state.x + "px, " + state.y +
				"px) rotate(" + state.rotation + "deg) scale(" + state.scale + ")";
			const percent = state.scale < 0.001 ? "<0.1%" : Math.round(state.scale * 1000) / 10 + "%";
			if (zoom.textContent !== percent) {
				zoom.textContent = percent;
				zoom.setAttribute("aria-label", "Zoom " + percent);
			}
			const angle = "Rotation " + state.rotation + "°";
			if (rotation.textContent !== angle) { rotation.textContent = angle; }
			zoomIn.disabled = state.scale >= maxScale;
			zoomOut.disabled = state.scale <= minScale;
			if (lastMode !== state.mode) {
				lastMode = state.mode;
				for (const button of modes) {
					button.setAttribute("aria-pressed", String(button.id === "image-" + state.mode));
				}
			}
			surface.classList.toggle("pannable", !!(state.limitX || state.limitY));
		}
		function schedule() {
			if (frame === null) { frame = requestAnimationFrame(paint); }
		}
		const cancel = gestures(surface, state, schedule, signal);
		const observer = new ResizeObserver(([entry]) => {
			if (signal.aborted) { return; }
			cancel();
			state.resize(entry.contentRect.width, entry.contentRect.height);
			schedule();
		});
		signal.addEventListener("abort", () => {
			observer.disconnect();
			if (frame !== null) { cancelAnimationFrame(frame); }
			img.removeAttribute("style");
			surface.classList.remove("pannable");
			zoom.textContent = rotation.textContent = "";
		}, { once: true });
		img.style.width = state.width + "px";
		img.style.height = state.height + "px";
		state.resize(surface.clientWidth, surface.clientHeight);
		observer.observe(surface);
		paint();
		return {
			state,
			action(name) {
				if (signal.aborted) { return; }
				if (name === "fit" || name === "actual") { state.reset(name); }
				else if (name === "in" || name === "out") { state.zoom(name === "in" ? step : 1 / step); }
				else if (name === "left" || name === "right") { state.rotate(name === "right" ? 1 : -1); }
				schedule();
			},
		};
	}

	// The dialog outlives individual files. A late fullscreen grant must be
	// released even if its requesting generation has already closed.
	function fullscreen(button, active) {
		// Native dialogs are ineligible fullscreen targets. The root keeps the
		// open modal in its top layer and preserves the existing focus trap.
		const root = document.documentElement;
		let pending = null;
		let exiting = false;
		let owned = false;
		const supported = () => document.fullscreenEnabled && root.requestFullscreen && document.exitFullscreen;
		function sync() {
			const entered = document.fullscreenElement === root;
			if (!entered) { owned = false; }
			const title = entered ? "Exit fullscreen" : "Enter fullscreen";
			for (const control of [button, document.getElementById("pdf-fullscreen")]) {
				if (!control) { continue; }
				control.setAttribute("aria-label", title);
				control.title = title;
				control.setAttribute("aria-pressed", String(entered));
				control.querySelector("use").setAttribute("href", "/static/vendor/lucide.svg#" + (entered ? "minimize" : "maximize"));
			}
		}
		function exit() {
			if (pending) { pending.cancelled = true; }
			if (!owned || document.fullscreenElement !== root) { return !!pending || exiting; }
			if (!exiting) {
				exiting = true;
				document.exitFullscreen().catch(sync).finally(() => { exiting = false; });
			}
			return true;
		}
		async function toggle(view) {
			if (exit() || !supported() || document.fullscreenElement) { return; }
			const request = pending = { cancelled: false };
			try {
				await root.requestFullscreen();
				owned = true;
				if (request.cancelled || active() !== view) { exit(); }
			} catch {
				// Denial leaves the CSS dialog usable.
			} finally {
				pending = null;
				sync();
			}
		}
		document.addEventListener("fullscreenchange", sync);
		document.addEventListener("fullscreenerror", sync);
		return { toggle, exit, supported };
	}

	function bind(modal, controller) {
		const element = name => document.getElementById("image-" + name);
		const transforms = ["out", "in", "fit", "actual", "left", "right"];
		const screen = fullscreen(element("fullscreen"), controller.active);
		const counter = element("position");
		const previous = element("prev"), next = element("next");
		function gallery(value) {
			counter.hidden = previous.hidden = next.hidden = !value;
			counter.textContent = value ? position(value) : "";
			if (!value) { return; }
			previous.disabled = value.index === 0;
			next.disabled = value.index === value.candidates.length - 1;
		}
		function ready(enabled) {
			for (const name of transforms) { element(name).disabled = !enabled; }
			element("zoom").hidden = !enabled;
		}
		function show() {
			for (const name of transforms) { element(name).hidden = false; }
			element("fullscreen").hidden = !screen.supported();
			ready(false);
		}
		function clear() {
			screen.exit();
			gallery(null);
			for (const name of [...transforms, "zoom", "fullscreen"]) { element(name).hidden = true; }
		}
		function action(name) {
			const view = controller.active();
			if (!view || modal.dataset.viewer !== "image") { return; }
			if (name === "prev" || name === "next") { controller.navigate(view, name === "prev" ? -1 : 1); }
			else if (name === "fullscreen") { void screen.toggle(view); }
			else if (name === "info") { controller.info(); }
			else { view.adapter?.viewer?.action(name); }
		}
		for (const name of [...transforms, "prev", "next", "fullscreen"]) {
			element(name).addEventListener("click", () => action(name));
		}
		modal.addEventListener("keydown", event => {
			if (event.key === "Escape" && (event.repeat || screen.exit())) {
				event.preventDefault();
				event.stopPropagation();
				return;
			}
			if (modal.dataset.viewer !== "image") { return; }
			const name = shortcut(event);
			if (!name || (name === "fullscreen" && !screen.supported())) { return; }
			event.preventDefault();
			event.stopPropagation();
			if (!event.repeat || name === "in" || name === "out") { action(name); }
		});
		return { gallery, show, ready, clear, exitFullscreen: screen.exit,
			toggleFullscreen: screen.toggle, fullscreenSupported: screen.supported };
	}

	return { Transform, snapshot, adjacent, position, shortcut, gestures, mount, bind };
})();
