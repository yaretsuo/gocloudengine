"use strict";

const { test } = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const path = require("node:path");

const source = name => fs.readFileSync(path.join(__dirname, "../../internal/web/static/js", name), "utf8");
const context = vm.createContext({});
vm.runInContext(source("preview-image.js"), context);
const viewer = vm.runInContext(source("image-viewer.js") + "\nImageViewer", context);
const { Transform, snapshot, adjacent, position, shortcut, gestures } = viewer;

function fit(width, height, w = 800, h = 600) {
	const state = new Transform(width, height);
	state.resize(w, h);
	return state;
}

test("fit uses rotated bounds, never enlarges and permits sub-10% scales", () => {
	assert.equal(fit(20, 10).scale, 1);
	assert.equal(fit(1600, 900).scale, .5);
	assert.equal(fit(900, 1600).scale, .375);
	for (const state of [fit(16384, 1, 320, 568), fit(1, 16384, 568, 320)]) {
		assert.equal(state.scale, 320 / 16384);
		state.zoom(.8);
		assert.equal(state.scale, 320 / 16384);
		state.rotate(1);
		assert.equal(state.scale, 568 / 16384);
		state.reset("actual");
		assert.equal(state.scale, 1);
	}
});

test("quarter turns preserve the viewed center until constrained by a new edge", () => {
	const t = fit(2000, 1000);
	t.reset("actual");
	t.pan(300, -100);
	t.rotate(1);
	assert.deepEqual([t.rotatedWidth, t.rotatedHeight, t.x, t.y], [1000, 2000, 100, 300]);
	t.rotate(1);
	t.rotate(1);
	assert.equal(t.rotation, 270);
	t.rotate(1);
	assert.deepEqual([t.rotation, t.x, t.y], [0, 300, -100]);
	t.rotate(-1);
	assert.equal(t.rotation, 270);
	t.reset("fit");
	assert.deepEqual([t.x, t.y, t.scale], [0, 0, .3]);
});

test("zoom anchors are invariant for stationary and moving gesture centers", () => {
	const t = fit(4000, 3000);
	t.reset("actual");
	t.pan(-70, 50);
	t.zoom(2, 70, 90);
	assert.deepEqual([t.x, t.y], [-210, 10]);
	t.zoom(.5, 70, 90, 90, 120);
	assert.deepEqual([t.x, t.y], [-50, 80]);
	t.zoom(2);
	assert.deepEqual([t.x, t.y], [-100, 160]);
});

test("per-axis pan constraints and manual resize", () => {
	const t = fit(1400, 300);
	t.reset("actual");
	t.pan(10000, 50);
	assert.deepEqual([t.x, t.y], [300, 0]);
	t.zoom(2);
	t.pan(-5000, -250);
	t.resize(2400, 400);
	assert.deepEqual([t.x, t.y, t.scale, t.mode], [-200, 0, 2, "manual"]);
	t.zoom(.1);
	assert.deepEqual([t.x, t.y], [0, 0]);
	t.reset("fit");
	t.resize(350, 600);
	assert.equal(t.scale, .25);
});

test("invalid inputs do not corrupt transforms or bypass scale limits", () => {
	const t = fit(1400, 1200);
	for (const value of [0, -1, NaN, Infinity, -Infinity, undefined]) {
		assert.throws(() => new Transform(value, 1), { name: "RangeError" });
		t.zoom(value);
		t.resize(value, 600);
		t.rotate(value === -1 ? 2 : value);
	}
	t.pan(Infinity, NaN);
	t.zoom(2, NaN);
	assert.deepEqual([t.x, t.y, t.rotation, t.scale], [0, 0, 0, .5]);
	t.zoom(Number.MAX_VALUE);
	assert.equal(t.scale, 8);
	t.zoom(Number.MIN_VALUE);
	assert.equal(t.scale, .1);
});

test("gallery keeps loaded order, excludes folders and unsupported files, deduplicates and stops at boundaries", () => {
	const row = (id, mime, kind = "file") => ({ kind, item: { id, mime } });
	const entries = [row("b", "IMAGE/JPEG"), row("pdf", "application/pdf"), row("a", "image/png"),
		row("folder", "image/png", "folder"), row("svg", "image/svg+xml"), row("text", "text/plain"),
		row("b", "image/jpeg"), row("gif", "image/gif")];
	const g = snapshot(entries, "a", true);
	entries.length = 0;
	assert.equal(position(g), "2 / 3 loaded");
	assert.equal(adjacent(g, -1).candidates[0].id, "b");
	assert.equal(adjacent(adjacent(g, -1), -1), null);
	assert.equal(adjacent(adjacent(g, 1), 1), null);
	assert.equal(position({ ...g, partial: false }), "2 / 3");
	assert.equal(snapshot(entries, "a", false), null);
});

test("shortcuts respect editable controls, IME, modifier keys and cancellation", () => {
	const event = { key: "R", shiftKey: true, target: { closest: () => null } };
	assert.equal(shortcut(event), "left");
	assert.equal(shortcut({ ...event, key: "ArrowRight", shiftKey: false }), "next");
	for (const field of ["ctrlKey", "altKey", "metaKey", "defaultPrevented", "isComposing"]) {
		assert.equal(shortcut({ ...event, [field]: true }), undefined);
	}
	assert.equal(shortcut({ ...event, target: { closest: () => true } }), undefined);
});

test("pinch, cancellation, lost capture and abort release all pointers and stop scheduling", () => {
	const surface = new EventTarget();
	const captured = new Set();
	surface.getBoundingClientRect = () => ({ left: 0, top: 0, width: 800, height: 600 });
	surface.setPointerCapture = id => captured.add(id);
	surface.hasPointerCapture = id => captured.has(id);
	surface.releasePointerCapture = id => captured.delete(id);
	const send = (type, pointerId, clientX) => surface.dispatchEvent(Object.assign(new Event(type),
		{ pointerId, clientX, clientY: 300, button: 0 }));
	const controller = new AbortController();
	const t = fit(2000, 1600);
	let updates = 0;
	gestures(surface, t, () => updates++, controller.signal);
	send("pointerdown", 1, 350);
	send("pointerdown", 2, 450);
	send("pointermove", 2, 550);
	assert.equal(t.scale, .75);
	send("pointercancel", 2, 550);
	send("pointermove", 1, 400);
	assert.equal(t.x, 100);
	send("lostpointercapture", 1, 400);
	send("pointermove", 1, 450);
	send("pointerdown", 3, 400);
	controller.abort();
	send("pointermove", 3, 450);
	assert.equal(captured.size, 0);
	assert.equal(updates, 2);
});
