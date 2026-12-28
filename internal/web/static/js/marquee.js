"use strict";

const marqueeThreshold = 5;
const marqueeEdge = 48;
const marqueeMaxSpeed = 900;
let marquee = null;
let marqueeClick = null;

function marqueeWorkspaceOpen() {
	return cardWorkspaceOpen() || (explorer.view === "search" && !document.getElementById("catalog-panel").hidden);
}

function currentMarquee(gesture) {
	return gesture.zone.isConnected && gesture.directory.isConnected && marqueeWorkspaceOpen() &&
		explorer.workspaceKey === gesture.workspaceKey && explorer.generation === gesture.generation &&
		session.read()?.epoch === gesture.epoch;
}

function cancelMarquee() {
	if (marquee) { finishMarquee(false); }
}

function finishMarquee(commit) {
	const gesture = marquee;
	const end = commit ? marqueePoint(gesture) : null;
	marquee = null;
	gesture.listeners.abort();
	if (!gesture.geometry) { return; }
	cancelAnimationFrame(gesture.frame);
	gesture.resize?.disconnect();
	if (gesture.zone.hasPointerCapture(gesture.pointerId)) {
		gesture.zone.releasePointerCapture(gesture.pointerId);
	}
	gesture.overlay.hidden = true;
	gesture.overlay.removeAttribute("style");
	gesture.toolbar.inert = false;
	if (!currentMarquee(gesture)) {
		clearDirectorySelection();
		return;
	}
	if (!commit) {
		for (const { entry } of gesture.geometry) {
			const selected = gesture.original.has(entry.key);
			if (selectedEntries.has(entry.key) !== selected) { selectEntry(entry, selected); }
		}
	} else {
		let nearest = null, distance = Infinity;
		const { x, y } = end;
		for (const { entry, left, top, right, bottom } of gesture.geometry) {
			if (!selectedEntries.has(entry.key)) { continue; }
			const dx = Math.max(left - x, 0, x - right);
			const dy = Math.max(top - y, 0, y - bottom);
			const squared = dx * dx + dy * dy;
			if (squared < distance) { nearest = entry; distance = squared; }
		}
		explorer.anchorKey = nearest?.key ?? null;
		setActiveKey(explorer.anchorKey);
		nearest?.control.focus({ preventScroll: true });
	}
	updateDirectorySelection();
}

function marqueeViewport(zone) {
	const rect = zone.getBoundingClientRect();
	const left = rect.left + zone.clientLeft;
	const top = rect.top + zone.clientTop;
	return { left, top, right: left + zone.clientWidth, bottom: top + zone.clientHeight };
}

function marqueePoint(gesture) {
	const { viewport, zone } = gesture;
	return {
		x: Math.max(viewport.left, Math.min(viewport.right, gesture.x)) - viewport.left + zone.scrollLeft,
		y: Math.max(viewport.top, Math.min(viewport.bottom, gesture.y)) - viewport.top + zone.scrollTop,
	};
}

function measureMarqueeCards(gesture) {
	const originX = gesture.viewport.left - gesture.zone.scrollLeft;
	const originY = gesture.viewport.top - gesture.zone.scrollTop;
	gesture.geometry = explorer.loadedOrder.map(entry => {
		const rect = entry.card.getBoundingClientRect();
		return { entry, left: rect.left - originX, top: rect.top - originY,
			right: rect.right - originX, bottom: rect.bottom - originY };
	});
	gesture.layoutDirty = false;
}

function prepareMarquee(gesture, event) {
	const { zone, directory } = gesture;
	try { zone.setPointerCapture(gesture.pointerId); }
	catch { cancelMarquee(); return false; }
	marqueeClick = gesture.pointerId;
	gesture.original = new Set(selectedEntries.keys());
	gesture.mode = event.shiftKey ? "add" : event.ctrlKey || event.metaKey ? "toggle" : "replace";
	explorer.revision++;
	measureMarqueeCards(gesture);
	gesture.toolbar.inert = true;
	// Dense grids use content-visibility. As cards come onscreen, their real
	// sizes can replace intrinsic estimates and change the layout.
	const watched = [zone, directory, ...directory.querySelectorAll(".file-grid")];
	const sizes = watched.map(node => [node.clientWidth, node.clientHeight]);
	gesture.resize = new ResizeObserver(() => {
		if (marquee !== gesture) { return; }
		if (!currentMarquee(gesture) || zone.clientWidth !== sizes[0][0] || zone.clientHeight !== sizes[0][1]) {
			cancelMarquee();
			return;
		}
		for (let i = 1; i < watched.length; i++) {
			const { clientWidth, clientHeight } = watched[i];
			if (clientWidth === sizes[i][0] && clientHeight === sizes[i][1]) { continue; }
			sizes[i] = [clientWidth, clientHeight];
			gesture.layoutDirty = true;
		}
		if (gesture.layoutDirty) { scheduleMarquee(gesture); }
	});
	for (const node of watched) { gesture.resize.observe(node, { box: "border-box" }); }
	return true;
}

function updateMarquee(gesture) {
	if (gesture.layoutDirty) { measureMarqueeCards(gesture); }
	const { x, y } = marqueePoint(gesture);
	const left = Math.min(gesture.start.x, x), right = Math.max(gesture.start.x, x);
	const top = Math.min(gesture.start.y, y), bottom = Math.max(gesture.start.y, y);
	const area = right > left && bottom > top;
	for (const bounds of gesture.geometry) {
		const { entry } = bounds;
		const hit = area && bounds.left < right && bounds.right > left && bounds.top < bottom && bounds.bottom > top;
		const original = gesture.original.has(entry.key);
		const selected = gesture.mode === "replace" ? hit : gesture.mode === "add" ? original || hit : original !== hit;
		if (selected !== selectedEntries.has(entry.key)) { selectEntry(entry, selected); }
	}
	const overlay = gesture.overlay;
	overlay.hidden = !area;
	overlay.style.transform = `translate(${left}px, ${top}px)`;
	overlay.style.width = `${right - left}px`;
	overlay.style.height = `${bottom - top}px`;
}

function scheduleMarquee(gesture) {
	if (gesture.frame) { return; }
	gesture.frame = requestAnimationFrame(function marqueeFrame(time) {
		gesture.frame = 0;
		if (!currentMarquee(gesture)) { cancelMarquee(); return; }
		const { zone, viewport, y } = gesture;
		const edge = Math.min(marqueeEdge, (viewport.bottom - viewport.top) / 2);
		const towardTop = Math.max(0, edge - (y - viewport.top));
		const towardBottom = Math.max(0, edge - (viewport.bottom - y));
		const speed = Math.max(-1, Math.min(1, (towardBottom - towardTop) / edge)) * marqueeMaxSpeed;
		const elapsed = Math.min(32, time - (gesture.lastTime ?? time));
		const scroll = zone.scrollTop;
		gesture.scrollCarry += speed * elapsed / 1000;
		const delta = Math.trunc(gesture.scrollCarry);
		gesture.scrollCarry -= delta;
		if (delta) { zone.scrollTop = scroll + delta; }
		updateMarquee(gesture);
		const canScroll = speed < 0 ? zone.scrollTop > 0 : speed > 0 && zone.scrollTop < zone.scrollHeight - zone.clientHeight;
		gesture.lastTime = canScroll ? time : null;
		if (canScroll) { scheduleMarquee(gesture); }
		else { gesture.scrollCarry = 0; }
	});
}

function bindMarquee(zone, directory) {
	const overlay = document.getElementById("selection-marquee");
	const toolbar = document.getElementById("selection-bar");
	window.addEventListener("pointerdown", () => { marqueeClick = null; }, true);
	window.addEventListener("click", event => {
		// MouseEvent is the legacy form of the click in some engines.
		if (marqueeClick === null || !event.detail || event.button !== 0 ||
			(event.pointerId > 0 && event.pointerId !== marqueeClick)) { return; }
		marqueeClick = null;
		event.preventDefault();
		event.stopImmediatePropagation();
	}, true);
	zone.addEventListener("pointerdown", event => {
		if (marquee || event.defaultPrevented || !event.isPrimary || event.button !== 0 || event.pointerType !== "mouse" ||
			!marqueeWorkspaceOpen() || !explorer.loadedOrder.length || menuSelection ||
			document.querySelector("dialog[open], .sidebar.is-open, #selection-overflow[open], #directory-create[open]") ||
			!event.target.matches("#drop-zone, .content-wrap, #file-browser, .file-sections, .file-section, .file-grid, #catalog-panel, #catalog-results")) { return; }
		const { clientX: x, clientY: y, pointerId } = event;
		const viewport = marqueeViewport(zone);
		if (x < viewport.left || x >= viewport.right || y < viewport.top || y >= viewport.bottom) { return; }
		const listeners = new AbortController();
		const options = { signal: listeners.signal, capture: true };
		const search = explorer.view === "search";
		const gesture = marquee = { zone, overlay, listeners, viewport, x, y, pointerId,
			directory: search ? document.getElementById("catalog-panel") : directory,
			toolbar: search ? document.querySelector("#catalog-panel .directory-header") : toolbar,
			start: { x: x - viewport.left + zone.scrollLeft, y: y - viewport.top + zone.scrollTop },
			workspaceKey: explorer.workspaceKey, generation: explorer.generation, epoch: session.read()?.epoch,
			frame: 0, scrollCarry: 0 };
		zone.addEventListener("selectstart", selection => selection.preventDefault(), options);
		window.addEventListener("pointermove", move => {
			if (move.pointerId !== pointerId) { return; }
			if (!(move.buttons & 1) || !currentMarquee(gesture)) { cancelMarquee(); return; }
			gesture.x = move.clientX;
			gesture.y = move.clientY;
			if (!gesture.geometry) {
				if (Math.hypot(gesture.x - x, gesture.y - y) < marqueeThreshold || !prepareMarquee(gesture, move)) { return; }
			}
			move.preventDefault();
			scheduleMarquee(gesture);
		}, options);
		window.addEventListener("pointerup", up => {
			if (up.pointerId !== pointerId || up.button !== 0) { return; }
			if (!gesture.geometry || !currentMarquee(gesture)) { cancelMarquee(); return; }
			gesture.x = up.clientX;
			gesture.y = up.clientY;
			updateMarquee(gesture);
			finishMarquee(true);
		}, options);
		const cancelPointer = event => {
			if (event.pointerId === pointerId) { cancelMarquee(); }
		};
		window.addEventListener("pointercancel", cancelPointer, options);
		zone.addEventListener("lostpointercapture", cancelPointer, options);
		zone.addEventListener("scroll", () => {
			if (gesture.geometry) { scheduleMarquee(gesture); }
			else { cancelMarquee(); }
		}, options);
		window.addEventListener("blur", cancelMarquee, { signal: listeners.signal });
		for (const type of ["resize", "pagehide", "dragenter", "dragstart"]) {
			window.addEventListener(type, cancelMarquee, options);
		}
		window.addEventListener("keydown", key => {
			if (!gesture.geometry) { return; }
			if (key.key === "Escape") { cancelMarquee(); }
			else if (key.key === "Tab") { cancelMarquee(); return; }
			else if (!["Delete", "F2", "Enter", " ", "ContextMenu", "F10", "Home", "End",
				"ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight", "a", "A", "/"].includes(key.key) ||
				key.target instanceof Element && key.target.closest("input, textarea, select, [contenteditable], dialog")) { return; }
			key.preventDefault();
			key.stopImmediatePropagation();
		}, options);
	});
}
