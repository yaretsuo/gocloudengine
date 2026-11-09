// Deterministic tests of SHIPPED session.js. No browser/backend E2E claim.
const { test } = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { webcrypto } = require("node:crypto");
const source = fs.readFileSync(path.join(__dirname, "../../internal/web/static/js/session.js"), "utf8");
const fixtureSource = fs.readFileSync(path.join(__dirname, "browser_fixture.js"), "utf8");
const key = "gce.session.v2", epochKey = "gce.session.epoch";
const old = { epoch: "fixture-epoch", status: "ready", access: "fixture-a1", refresh: "fixture-r1" };
const next = { ...old, access: "fixture-a2", refresh: "fixture-r2" };

function deferred() {
    let resolve, reject;
    const promise = new Promise((yes, no) => { resolve = yes; reject = no; });
    return { promise, resolve, reject };
}

function harness() {
    const data = new Map([[key, JSON.stringify(old)], [epochKey, old.epoch]]);
    const tabs = [], requests = [], queue = [];
    let held = false;
    function pump() {
        if (held || !queue.length) { return; }
        const entry = queue.shift();
        entry.signal.removeEventListener("abort", entry.abort);
        held = true;
        Promise.resolve().then(() => entry.fn({ name: key })).then(entry.resolve, entry.reject).finally(() => {
            held = false;
            pump();
        });
    }
    const locks = {
        request(name, { signal }, fn) {
            assert.equal(name, key);
            return new Promise((resolve, reject) => {
                const entry = { signal, fn, resolve, reject };
                entry.abort = () => {
                    queue.splice(queue.indexOf(entry), 1);
                    reject(Object.assign(new Error(), { name: "AbortError" }));
                };
                signal.addEventListener("abort", entry.abort, { once: true });
                queue.push(entry);
                pump();
            });
        },
    };
    function tab() {
        const listeners = new Set(), timers = new Map();
        let timerId = 0;
        const state = { listeners, timers, readHook: null, lockHook: null };
        const storage = {
            getItem(k) { return state.readHook ? state.readHook(k, () => data.get(k) ?? null) : data.get(k) ?? null; },
            setItem(k, value) { data.set(k, value); },
            removeItem(k) { data.delete(k); },
        };
        const window = {
            localStorage: storage, crypto: webcrypto,
            navigator: { locks: {
                request(name, options, fn) {
                    return locks.request(name, options, async lock => {
                        state.lockHook?.();
                        try { return await fn(lock); }
                        finally { state.lockLeft?.(); }
                    });
                },
            } },
            async fetch(url, options) {
                const response = deferred();
                requests.push({ url, body: JSON.parse(options.body), response });
                state.requested?.resolve();
                return response.promise;
            },
            addEventListener(type, fn) { if (type === "storage") { listeners.add(fn); state.listening?.resolve(); } },
            removeEventListener(type, fn) { assert.equal(type, "storage"); listeners.delete(fn); },
            StorageEvent: class { constructor(type, values) { this.type = type; Object.assign(this, values); } },
            dispatchEvent(event) { for (const fn of [...listeners]) { fn(event); } },
        };
        vm.runInNewContext(fixtureSource, { window });
        state.visibility = () => window.__gceBrowserFixture.refreshVisibility({ getItem: k => data.get(k) ?? null }, old);
        vm.runInNewContext(source, { window, AbortController, Uint8Array,
            setTimeout(fn, ms) { const id = ++timerId; timers.set(id, { fn, ms }); return id; },
            clearTimeout(id) { timers.delete(id); },
        });
        state.api = window.CloudSession.create();
        state.emit = k => { for (const fn of [...listeners]) { fn({ key: k }); } };
        state.expire = () => { assert.equal(timers.size, 1); [...timers.values()][0].fn(); };
        tabs.push(state);
        return state;
    }
    return { data, requests, tab, async clean() {
        // Drain settled fire-and-forget logout jobs; no unresolved HTTP remains.
        await new Promise(setImmediate);
        for (const t of tabs) { assert.equal(t.listeners.size, 0); assert.equal(t.timers.size, 0); }
    } };
}

function reply(request, value = next) {
    request.response.resolve({ ok: true, status: 200,
        json: async () => ({ access_token: value.access, refresh_token: value.refresh }) });
}

test("two lock contenders: stale refreshing after lock grant waits for ready, one refresh", { timeout: 5000 }, async () => {
    const h = harness(), a = h.tab(), b = h.tab();
    a.requested = deferred();
    const first = a.api.refresh(old);
    await a.requested.promise;
    assert.equal(h.requests.length, 1);
    b.listening = deferred();
    const acquired = deferred();
    const gate = b.visibility(); // SAME adapter as the Chromium regression.
    b.lockHook = () => { gate.enter(); acquired.resolve(); };
    b.lockLeft = () => gate.leave();
    b.readHook = k => gate.getItem(k);
    const second = b.api.refresh(old);
    reply(h.requests[0]);
    assert.equal((await first).access, next.access);
    await acquired.promise;
    await Promise.race([b.listening.promise, second]);
    assert.ok(gate.snapshot().staleReads >= 2);
    assert.equal(gate.snapshot().released, false);
    assert.equal(JSON.parse(h.data.get(key)).status, "ready");
    assert.equal(h.data.get(epochKey), old.epoch, "pending visibility must not revoke the family");
    assert.equal(h.requests.length, 1);
    let settled = false;
    second.then(() => { settled = true; }, () => { settled = true; });
    await Promise.resolve();
    assert.equal(settled, false);
    gate.release(); // Explicit visibility barrier, no sleeps or polling.
    assert.equal((await second).access, next.access);
    assert.equal(h.requests.length, 1);
    assert.equal(h.requests[0].body.refresh_token, old.refresh);
    await h.clean();
    assert.equal(gate.snapshot().lockHeld, false);
});

test("ready notification before subscription is recovered by the subscribed re-read", { timeout: 5000 }, async () => {
    const h = harness(), b = h.tab();
    h.data.set(key, JSON.stringify({ ...old, status: "refreshing" }));
    let first = true;
    b.readHook = (k, raw) => {
        if (k !== key || !first) { return raw(); }
        first = false;
        const stale = raw();
        h.data.set(key, JSON.stringify(next));
        b.emit(key); // Deliberately lost notification, BEFORE the listener.
        return stale;
    };
    assert.equal((await b.api.refresh(old)).access, next.access);
    assert.equal(h.requests.length, 0);
    await h.clean();
});

test("ready already visible at lock grant does not wait or send another refresh", async () => {
    const h = harness(), b = h.tab();
    h.data.set(key, JSON.stringify(next));
    assert.equal((await b.api.refresh(old)).access, next.access);
    assert.equal(h.requests.length, 0);
    await h.clean();
});

test("deadline re-read recovers published ready even if no notification arrived", { timeout: 5000 }, async () => {
    const h = harness(), b = h.tab();
    h.data.set(key, JSON.stringify({ ...old, status: "refreshing" }));
    b.listening = deferred();
    const pending = b.api.refresh(old);
    await b.listening.promise;
    h.data.set(key, JSON.stringify(next));
    b.expire();
    assert.equal((await pending).access, next.access);
    assert.equal(h.requests.length, 0);
    await h.clean();
});

test("orphan intent has bounded failure, invalidates epoch and never retries refresh", { timeout: 5000 }, async () => {
    const h = harness(), b = h.tab();
    h.data.set(key, JSON.stringify({ ...old, status: "refreshing" }));
    b.listening = deferred();
    const pending = b.api.refresh(old);
    const rejected = assert.rejects(pending, { code: "signin_required" });
    await b.listening.promise;
    b.expire(); // Controlled deadline: cannot prove the previous result.
    await rejected;
    assert.notEqual(h.data.get(epochKey), old.epoch);
    assert.deepEqual(h.requests.map(r => r.url), ["/api/v1/auth/logout"]);
    reply(h.requests[0]);
    await assert.rejects(b.api.refresh(old), { code: "session_changed" });
    await h.clean();
});

for (const reason of ["logout", "account switch", "clear"]) {
    test(`${reason} while waiting cannot publish or return another session`, { timeout: 5000 }, async () => {
        const h = harness(), b = h.tab();
        h.data.set(key, JSON.stringify({ ...old, status: "refreshing" }));
        b.listening = deferred();
        const pending = b.api.refresh(old);
        const rejected = assert.rejects(pending, { code: "session_changed" });
        await b.listening.promise;
        if (reason === "clear") { h.data.clear(); }
        else {
            h.data.set(epochKey, "other-epoch");
            if (reason === "account switch") { h.data.set(key, JSON.stringify({ ...next, epoch: "other-epoch" })); }
        }
        b.emit(reason === "clear" ? null : epochKey);
        await rejected;
        if (reason !== "clear") { assert.equal(h.data.get(epochKey), "other-epoch"); }
        assert.deepEqual(h.requests.map(r => r.url), ["/api/v1/auth/logout"]);
        reply(h.requests[0]);
        await h.clean();
    });
}

test("a notification with unchanged credentials is not proof of rotation", { timeout: 5000 }, async () => {
    const h = harness(), b = h.tab();
    h.data.set(key, JSON.stringify({ ...old, status: "refreshing" }));
    b.listening = deferred();
    const pending = b.api.refresh(old);
    const rejected = assert.rejects(pending, { code: "signin_required" });
    await b.listening.promise;
    h.data.set(key, JSON.stringify(old));
    b.emit(key);
    await rejected;
    assert.deepEqual(h.requests.map(r => r.url), ["/api/v1/auth/logout"]);
    reply(h.requests[0]);
    await h.clean();
});
