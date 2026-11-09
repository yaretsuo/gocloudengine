// Deterministic helper tests, not real Chromium or auth/backend E2E.
const { test } = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const source = fs.readFileSync(require("node:path").join(__dirname, "browser_fixture.js"), "utf8");

function fixture(timers = { setTimeout, clearTimeout }) {
    const window = { ...timers, addEventListener() {} };
    const context = vm.createContext({ window });
    vm.runInContext(source, context);
    return { api: window.__gceBrowserFixture, context };
}

test("former predicate accepts absent result and the next evaluation throws", () => {
    const { context } = fixture();
    assert.equal(vm.runInContext("window.result !== null", context), true);
    assert.throws(() => vm.runInContext("result", context), { name: "ReferenceError" });
});

test("pending request cannot complete until its real promise settles", async () => {
    const { api } = fixture();
    let release;
    api.start(() => new Promise(resolve => { release = resolve; }));
    const result = api.wait(5000);
    let completed = false;
    result.then(() => { completed = true; });
    await Promise.resolve();
    assert.equal(completed, false);
    assert.equal(api.snapshot().state, "pending");
    release({ status: 200 });
    assert.deepEqual(await result, { status: 200 });
});

test("missing or replaced document state rejects, rather than inventing success", async () => {
    const old = fixture().api;
    old.start(() => ({ status: 200 }));
    assert.deepEqual(await old.wait(5000), { status: 200 });
    const fresh = fixture().api;
    await assert.rejects(fresh.wait(5000), /fixture_operation_missing/);
    assert.equal(fresh.snapshot().state, "idle");
});

test("synchronous and asynchronous errors settle with redacted diagnostics", async () => {
    const { api } = fixture();
    for (const task of [
        () => { throw new TypeError("secret-token-must-not-appear"); },
        () => Promise.reject(new ReferenceError("secret-token-must-not-appear")),
    ]) {
        api.start(task);
        await assert.rejects(api.wait(5000), error =>
            error.message.startsWith("fixture_operation_rejected:") && !error.message.includes("secret-token"));
        assert.equal(api.snapshot().state, "rejected");
        assert.equal(JSON.stringify(api.snapshot()).includes("secret-token"), false);
    }
});

test("timeout is bounded by a controlled timer and does not claim completion", async () => {
    let fire, observedTimeout;
    const { api } = fixture({
        setTimeout(fn, ms) { fire = fn; observedTimeout = ms; return 1; },
        clearTimeout() {},
    });
    api.start(() => new Promise(() => {}));
    const result = api.wait(123);
    const rejected = assert.rejects(result, /fixture_operation_timeout/);
    assert.equal(observedTimeout, 123);
    fire();
    await rejected;
    assert.equal(api.snapshot().state, "pending");
    assert.equal(api.snapshot().waitTimedOut, true);
});

test("diagnostics omit values and a second start cannot overwrite pending work", async () => {
    const { api } = fixture();
    let finish;
    api.start(() => new Promise(resolve => { finish = resolve; }));
    assert.throws(() => api.start(() => ({ status: 200 })), /fixture_operation_pending/);
    finish({ status: 401, access: "secret-token-must-not-appear", error: "signin_required" });
    assert.equal((await api.wait(5000)).status, 401);
    assert.equal(api.snapshot().httpStatus, 401);
    assert.equal(api.snapshot().sessionCode, "signin_required");
    assert.equal(JSON.stringify(api.snapshot()).includes("secret-token"), false);
});

test("function-valued setup is auto-invoked, while explicit setup returns armed gate data", () => {
    // Mirrors Playwright UtilityScript.evaluate's documented auto-detection.
    const window = {};
    const context = vm.createContext({ window });
    const evaluate = (script, arg) => {
        const result = vm.runInContext(script, context);
        return typeof result === "function" ? result(arg) : result;
    };
    evaluate("window.hold=true;window.release=()=>{window.hold=false;};");
    assert.equal(window.hold, false, "the former setup immediately released visibility");

    const script = fs.readFileSync(require("node:path").join(__dirname, "b4_browser.py"), "utf8")
        .match(/return page\.evaluate\("""([\s\S]*?)""", controlled_visibility\)/)[1];
    const old = { epoch: "secret-epoch", access: "secret-access", refresh: "secret-refresh" };
    context.old = old;
    context.localStorage = { getItem() { return null; }, removeItem() {} };
    context.addEventListener = () => {};
    context.CloudSession = { create(options) { return options; } };
    context.__gceBrowserFixture = fixture().api;
    const state = evaluate(script, true);
    assert.equal(state.lockHeld, false);
    assert.equal(state.released, false);
    assert.equal(state.staleReads, 0);
    assert.throws(() => window.visibilityGate.release(), /fixture_visibility_not_waiting/);
    assert.equal(JSON.stringify(state).includes("secret-"), false);
});

test("visibility requires a held lock and two stale reads; release emits one event", () => {
    const events = [];
    const window = {
        addEventListener() {},
        dispatchEvent(event) { events.push(event.key); },
        StorageEvent: class { constructor(type, values) { Object.assign(this, values); } },
    };
    vm.runInNewContext(source, { window });
    const key = "gce.session.v2";
    const gate = window.__gceBrowserFixture.refreshVisibility({ getItem() { return "ready-value"; } }, { access: "secret-access" });
    assert.equal(gate.getItem(key), "ready-value", "no stale injection before lock grant");
    assert.throws(() => gate.release(), /fixture_visibility_not_waiting/);
    gate.enter();
    assert.equal(JSON.parse(gate.getItem(key)).status, "refreshing");
    assert.throws(() => gate.release(), /fixture_visibility_not_waiting/);
    assert.equal(JSON.parse(gate.getItem(key)).status, "refreshing");
    gate.release();
    assert.equal(gate.getItem(key), "ready-value");
    assert.deepEqual(events, [key]);
    assert.throws(() => gate.release(), /fixture_visibility_not_waiting/);
    gate.leave();
    assert.equal(gate.snapshot().lockHeld, false);
    assert.equal(JSON.stringify(gate.snapshot()).includes("secret-access"), false);
});
