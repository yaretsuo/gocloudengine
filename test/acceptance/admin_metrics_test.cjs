const { test } = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const scripts = ["storage-metrics.js", "admin-metrics.js", "admin-runtime.js"].map(file =>
    fs.readFileSync(path.join(__dirname, "../../internal/web/static/js", file), "utf8"));
const { AdminMetrics: metrics, AdminRuntime: runtime } = vm.runInNewContext(
    scripts.join("\n") + "\n({ AdminMetrics, AdminRuntime });", { AbortController });

test("binary units round from exact bytes and promote a rounded 1024", () => {
    const max = "9223372036854775807";
    const examples = [
        ["0", "0\u00a0B"], ["1023", "1,023\u00a0B"], ["1024", "1\u00a0KiB"],
        ["1536", "1.5\u00a0KiB"], ["1234", "1.21\u00a0KiB"], ["1048575", "1\u00a0MiB"],
        ["1073741824", "1\u00a0GiB"], ["1099511627776", "1\u00a0TiB"],
        ["1125899906842624", "1\u00a0PiB"], [max, "8\u00a0EiB"],
    ];
    for (const [value, expected] of examples) { assert.equal(metrics.bytes(value).text, expected); }
    assert.equal(metrics.bytes(max).exact, "9,223,372,036,854,775,807\u00a0B");
    assert.equal(metrics.bytes(null, true).text, "Unlimited");
    assert.equal(metrics.bytes(null).text, "Unknown");
    for (const value of [undefined, "", "-1", "18446744073709551616", Number(max)]) {
        assert.equal(metrics.bytes(value, true).text, "Unknown");
    }
    assert.equal(metrics.counter({ total: Number(max), total_exact: max }, "total"), "9,223,372,036,854,775,807");
    assert.equal(metrics.counter({ total: Number(max) }, "total"), "Unknown");
    assert.equal(metrics.counter({ total: 0 }, "total"), "0");
});

test("durations and CPU limits retain their units and fractional precision", () => {
    assert.equal(metrics.duration(183600), "2d 3h");
    assert.equal(metrics.duration(11280), "3h 8m");
    assert.equal(metrics.duration(492.8), "8m 12s");
    assert.equal(metrics.duration(0.42), "0.42\u00a0s");
    assert.equal(metrics.duration(null), "Unknown");
    assert.equal(metrics.cpuTime("9223372036854775807"), "106,751,991d 4h");
    assert.equal(metrics.vcpu({ numerator: "50000", denominator: "100000" }), "0.5\u00a0vCPU");
    assert.equal(metrics.vcpu({ numerator: "1", denominator: "100000" }), "<0.01\u00a0vCPU");
});

test("uptime and the displayed CPU sample interval use compact whole seconds", () => {
    for (const [seconds, text] of [[0, "0s"], [27.9, "27s"], [332.9, "5m 32s"], [8041, "2h 14m"], [288000, "3d 8h"]]) {
        assert.equal(metrics.uptime(seconds), text);
    }
    assert.equal(metrics.uptime(null), "Unknown");
    const sample = metrics.sampleInterval(15014321n);
    assert.equal(sample.text, "15s sample");
    assert.equal(sample.exact, "15.014321\u00a0s");
});

test("uptime boundaries switch units at the minute, hour and day", () => {
    for (const [seconds, text] of [
        [0, "0s"], [59, "59s"], [60, "1m 0s"], [3599, "59m 59s"],
        [3600, "1h 0m"], [86399, "23h 59m"], [86400, "1d 0h"], [365 * 86400, "365d 0h"],
    ]) {
        assert.equal(metrics.uptime(seconds), text);
    }
});

const half = { numerator: "1", denominator: "2" };
function sample(time, usage, capacity = half, series = "first") {
    return { series_id: series, sample_usec: String(time), cpu_usage_usec: String(usage), cpu_capacity: capacity };
}

test("CPU deltas use server time and exact fractions at int64 scale", () => {
    const origin = 9223372036840000000n;
    const a = runtime.cpuSample(sample(origin, origin));
    const b = runtime.cpuSample(sample(origin + 8000000n, origin + 2400000n));
    assert.equal(runtime.measure(a, b).text, "60.0%");
    const at = (delta, capacity = half) => runtime.cpuSample(sample(origin + 8000000n, origin + delta, capacity));
    assert.equal(runtime.measure(a, at(6000000n)).text, "150.0%");
    assert.equal(runtime.measure(a, at(0n)).text, "0.0%");
    assert.equal(runtime.measure(a, at(1n)).text, "<0.1%");
    assert.equal(runtime.measure(a, at(2400000n, { numerator: "50", denominator: "100" })).text, "60.0%");
    const privateA = runtime.cpuSample(sample(0, 0, null));
    const privateB = runtime.cpuSample(sample(8000000, 2400000, null));
    assert.equal(runtime.measure(privateA, privateB).basis, "one_cpu");
    assert.equal(runtime.measure(privateA, privateB).text, "30.0%");
});

test("CPU re-arms after reset, series or capacity change and drops late samples", () => {
    const a = runtime.cpuSample(sample(1000, 10));
    assert.equal(runtime.measure(null, a).text, "Measuring…");
    for (const changed of [
        sample(2000, 1), sample(0, 10, half, "new"), sample(2000, 20, null), sample(45001000, 20),
    ]) {
        assert.equal(runtime.measure(a, runtime.cpuSample(changed)).text, "Measuring…");
    }
    assert.equal(runtime.measure(a, runtime.cpuSample(sample(1000, 12))), null);
    assert.equal(runtime.measure(a, runtime.cpuSample(sample(999, 12))), null);
    assert.equal(runtime.cpuSample({ ...sample(0, 0), cpu_usage_usec: 0 }), null);
});

function fixture() {
    const timers = new Map(), requests = [], states = [];
    let now = 0, active = true;
    const clock = {
        Date: { now: () => now },
        setTimeout(fn, delay) {
            const handle = Symbol();
            timers.set(handle, { fn, at: now + delay });
            return handle;
        },
        clearTimeout: handle => timers.delete(handle),
    };
    const poll = runtime.poll({
        active: () => active, clock, publish: state => states.push(state),
        read: signal => new Promise((resolve, reject) => {
            requests.push({ signal, resolve, at: now });
            signal.addEventListener("abort", () => reject(signal.reason), { once: true });
        }),
    });
    const flush = () => new Promise(setImmediate);
    async function advance(ms) {
        const target = now + ms;
        while (true) {
            const entry = [...timers.entries()].sort((a, b) => a[1].at - b[1].at)[0];
            if (!entry || entry[1].at > target) { break; }
            const [handle, timer] = entry;
            timers.delete(handle);
            now = timer.at;
            timer.fn();
            await flush();
        }
        now = target;
    }
    return { poll, requests, states, advance, flush, setActive(value) { active = value; } };
}

test("poll times out, backs off 30/60 seconds, and expires a stale reading", async () => {
    const { poll, requests, states, advance, flush } = fixture();
    poll.resume();
    poll.resume();
    requests[0].resolve(sample(0, 0));
    await flush();
    await advance(15000);
    requests[1].resolve(sample(15000000, 3000000));
    await flush();
    assert.equal(states.at(-1).cpu.text, "40.0%");
    await advance(17999);
    assert.equal(requests[2].signal.aborted, false);
    await advance(1);
    assert.equal(requests[2].signal.aborted, true);
    await advance(26999);
    assert.equal(states.at(-1).cpu.text, "40.0%");
    await advance(1);
    assert.equal(states.at(-1).cpu.text, "Unknown");
    assert.equal(states.at(-1).lastSample, 15000);
    await advance(3000);
    assert.deepEqual(requests.map(r => r.at), [0, 15000, 30000, 63000]);
    await advance(62999);
    assert.equal(requests.length, 4);
    await advance(1);
    assert.equal(requests[4].at, 126000);
    requests[4].resolve(sample(126000000, 9000000));
    await flush();
    assert.equal(states.at(-1).cpu.text, "Measuring…");
    await advance(15000);
    assert.equal(requests[5].at, 141000);
    poll.pause();
});

test("pause cancels work, discards the pair and safely resumes while abort settles", async () => {
    const f = fixture();
    f.poll.resume();
    f.requests[0].resolve(sample(0, 10));
    await f.flush();
    await f.advance(15000);
    f.setActive(false);
    f.poll.pause();
    assert.equal(f.requests[1].signal.aborted, true);
    f.poll.resume();
    assert.equal(f.requests.length, 2);
    f.setActive(true);
    f.poll.resume();
    assert.equal(f.requests.length, 2);
    await f.flush();
    assert.equal(f.requests.length, 3);
    f.requests[2].resolve(sample(15001000, 20));
    await f.flush();
    assert.equal(f.states.at(-1).cpu.text, "Measuring…");
    f.setActive(false);
    f.poll.pause();
    await f.advance(90000);
    assert.equal(f.requests.length, 3);
});

test("the first timeout reports Unknown while waiting for the first retry", async () => {
    const { poll, states, advance } = fixture();
    poll.resume();
    await advance(3000);
    assert.equal(states.at(-1).cpu.text, "Unknown");
    poll.pause();
});
