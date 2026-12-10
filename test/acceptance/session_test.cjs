// Deterministic two-tab tests of the shipped session manager.
const { test } = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { webcrypto } = require("node:crypto");

const source = fs.readFileSync(path.join(__dirname, "../../internal/web/static/js/session.js"), "utf8");
const old = { epoch: "fixture-epoch", status: "ready", access: "fixture-a1", refresh: "fixture-r1" };
const next = { ...old, access: "fixture-a2", refresh: "fixture-r2" };
const key = "gce.session.v2";
const epochKey = "gce.session.epoch";

function deferred() {
    let resolve, reject;
    const promise = new Promise((yes, no) => { resolve = yes; reject = no; });
    return { promise, resolve, reject };
}

function fixture() {
    const local = new Map([[epochKey, old.epoch], [key, JSON.stringify(old)]]);
    const records = new Map();
    const requests = [];
    let lastLock = Promise.resolve();
    const transport = {
        storage: {
            getItem: key => local.get(key) ?? null,
            setItem: (key, value) => local.set(key, value),
            removeItem: key => local.delete(key),
        },
        records: {
            get: async epoch => records.get(epoch),
            set: async value => records.set(value.epoch, value),
            remove: async epoch => records.delete(epoch),
        },
        locks: {
            request(name, _options, fn) {
                assert.equal(name, key);
                const result = lastLock.then(fn);
                lastLock = result.catch(() => {});
                return result;
            },
        },
        fetch: async (url, options) => {
            const response = deferred();
            requests.push({ url, body: JSON.parse(options.body), response });
            if (url.endsWith("/logout")) { return { ok: true, status: 204 }; }
            return response.promise;
        },
    };
    function tab(overrides = {}) {
        const window = { navigator: {}, crypto: webcrypto };
        vm.runInNewContext(source, { window, AbortController, Uint8Array, setTimeout, clearTimeout });
        return window.CloudSession.create({ ...transport, ...overrides });
    }
    const requested = async index => {
        while (!requests[index]) { await new Promise(setImmediate); }
        return requests[index];
    };
    return { local, records, requests, requested, tab };
}

function reply(request, value = next) {
    request.response.resolve({ ok: true, status: 200,
        json: async () => ({ access_token: value.access, refresh_token: value.refresh }) });
}

test("migrates the previous cache and reloads without localStorage credentials", async () => {
    const h = fixture();
    const a = h.tab(), b = h.tab();
    await Promise.all([a.load(), b.load()]);
    assert.equal(a.read().access, old.access);
    assert.equal(b.read().access, old.access);
    assert.deepEqual([...h.local], [[epochKey, old.epoch]]);
    assert.equal(h.requests.length, 0);
});

test("two tabs share the committed rotation and send one refresh", { timeout: 5000 }, async () => {
    const h = fixture(), a = h.tab(), b = h.tab();
    await Promise.all([a.load(), b.load()]);
    const first = a.refresh(a.read()), second = b.refresh(b.read());
    const req = await h.requested(0);
    assert.equal(req.body.refresh_token, old.refresh);
    assert.equal(h.records.get(old.epoch).status, "refreshing");
    reply(req);
    assert.equal((await first).access, next.access);
    assert.equal((await second).access, next.access);
    assert.equal(h.requests.length, 1);
    assert.equal(h.local.has(key), false);
});

test("an abandoned refresh is never sent again", async () => {
    const h = fixture(), a = h.tab();
    await a.load();
    h.records.set(old.epoch, { ...old, status: "refreshing" });
    await assert.rejects(a.refresh(old), { code: "signin_required" });
    assert.equal(a.read(), null);
    assert.equal(h.records.has(old.epoch), false);
    assert.deepEqual(h.requests.map(r => r.url), ["/api/v1/auth/logout"]);
});

test("logout invalidates a late refresh across tabs", { timeout: 5000 }, async () => {
    const h = fixture(), a = h.tab(), b = h.tab();
    await Promise.all([a.load(), b.load()]);
    const refreshing = a.refresh(old);
    const req = await h.requested(0);
    await b.logout();
    reply(req);
    await assert.rejects(refreshing, { code: "signin_required" });
    assert.equal(a.read(), null);
    assert.equal(b.read(), null);
    assert.notEqual(h.local.get(epochKey), old.epoch);
    assert.equal(h.records.has(old.epoch), false);
});

test("without Web Locks a refresh never sends credentials", async () => {
    const h = fixture(), a = h.tab({ locks: null });
    await a.load();
    await assert.rejects(a.refresh(old), { code: "refresh_unavailable" });
    assert.equal(h.requests.length, 0);
});

test("late security completion and sign out leave the replacement generation intact", { timeout: 5000 }, async () => {
    const h = fixture(), oldTab = h.tab(), newTab = h.tab();
    await oldTab.load();
    const captured = oldTab.read();
    const signingIn = newTab.login({ email: "fixture@example.invalid" });
    const request = await h.requested(1);
    reply(request, next);
    await signingIn;
    const generation = newTab.epoch();
    const requestCount = h.requests.length;

    await oldTab.discard(captured);
    await oldTab.logout(captured);
    assert.equal(newTab.epoch(), generation);
    assert.equal(newTab.read().access, next.access);
    assert.equal(h.records.get(generation).refresh, next.refresh);
    assert.equal(h.requests.length, requestCount);
});
