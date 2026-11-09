/* Test-only completion tracking; installed before every fixture document. */
(function (root) {
    "use strict";
    const errorNames = new Set(["Error", "TypeError", "ReferenceError", "SyntaxError", "AbortError", "SecurityError"]);
    const sessionCodes = new Set(["signin_required", "session_changed", "session_busy", "refresh_unavailable"]);
    const exceptions = [];
    let operation = null;
    let serial = 0;
    const errorType = error => errorNames.has(error?.name) ? error.name : "OtherError";
    function record(error) {
        exceptions.push(errorType(error));
        if (exceptions.length > 8) { exceptions.shift(); }
    }
    root.addEventListener("error", event => record(event.error));
    root.addEventListener("unhandledrejection", event => record(event.reason));

    function snapshot() {
        const value = operation?.value;
        return {
            state: operation?.state ?? "idle",
            id: operation?.id ?? null,
            errorType: operation?.errorType ?? null,
            waitTimedOut: operation?.waitTimedOut ?? false,
            httpStatus: Number.isInteger(value?.status) ? value.status : null,
            ok: value?.ok === true,
            sessionCode: sessionCodes.has(value?.error) ? value.error : null,
            exceptions: [...exceptions],
        };
    }
    function start(task) {
        if (operation?.state === "pending") { throw new Error("fixture_operation_pending"); }
        const current = { id: ++serial, state: "pending" };
        operation = current;
        let work;
        try { work = task(); } catch (error) { work = Promise.reject(error); }
        // Store rejection as a settled outcome too; never lose an unhandled
        // rejection while Python starts the other tab or waits for an HTTP gate.
        current.done = Promise.resolve(work).then(value => {
            current.state = "fulfilled";
            current.value = value;
            return true;
        }, error => {
            current.state = "rejected";
            current.errorType = errorType(error);
            return false;
        });
        return snapshot();
    }
    function wait(timeout) {
        const current = operation;
        if (!current) { return Promise.reject(new Error("fixture_operation_missing")); }
        return new Promise((resolve, reject) => {
            const timer = root.setTimeout(() => {
                current.waitTimedOut = true;
                reject(new Error("fixture_operation_timeout"));
            }, timeout);
            current.done.then(ok => {
                root.clearTimeout(timer);
                if (ok) { resolve(current.value); }
                else { reject(new Error("fixture_operation_rejected:" + current.errorType)); }
            });
        });
    }
    function refreshVisibility(storage, expected) {
        // Test-only renderer-cache model. All state lives in this closure;
        // setup must never return a release function to Playwright.evaluate.
        const key = "gce.session.v2";
        const stale = JSON.stringify({ ...expected, status: "refreshing" });
        let lockHeld = false, released = false, staleReads = 0;
        return Object.freeze({
            enter() { lockHeld = true; },
            leave() { lockHeld = false; },
            getItem(k) {
                if (k === key && lockHeld && !released) {
                    staleReads++;
                    return stale;
                }
                return storage.getItem(k);
            },
            release() {
                // Two reads prove the initial lock callback AND the subscribed
                // re-read. An early/mistaken call cannot silently disarm this.
                if (!lockHeld || staleReads < 2 || released) { throw new Error("fixture_visibility_not_waiting"); }
                released = true;
                root.dispatchEvent(new root.StorageEvent("storage", { key }));
            },
            snapshot() { return { lockHeld, released, staleReads }; },
        });
    }
    // A new document starts idle. Missing/reloaded state can never count as
    // completion; a navigation during wait destroys its execution context.
    root.__gceBrowserFixture = Object.freeze({ start, wait, snapshot, refreshVisibility });
})(window);
