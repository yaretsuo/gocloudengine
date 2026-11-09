/* Same-origin session coordination. Never put credentials in notifications/logs. */
(function (root) {
	"use strict";
	function createSession(options = {}) {
		const storage = options.storage || root.localStorage;
		const locks = options.locks === undefined ? root.navigator.locks : options.locks;
		const transport = options.fetch || root.fetch.bind(root);
		const timeout = options.timeout || 15000;
		const key = "gce.session.v2", epochKey = "gce.session.epoch";
		// getRandomValues also works on HTTP dev origins where randomUUID and
		// Web Locks are unavailable. The epoch needs collision-resistant IDs.
		const random = () => Array.from(root.crypto.getRandomValues(new Uint8Array(16)), (value) => value.toString(16).padStart(2, "0")).join("");
		const failure = (code) => Object.assign(new Error(code), { code });
		const epoch = () => storage.getItem(epochKey);
		function read() {
			try {
				const value = JSON.parse(storage.getItem(key));
				return value && value.epoch === epoch() ? value : null;
			} catch { return null; }
		}
		function save(value) {
			// The independent epoch is an invalidation barrier, including a logout
			// between this comparison and setItem. Readers validate it again.
			if (value.epoch !== epoch()) { throw failure("session_changed"); }
			storage.setItem(key, JSON.stringify(value));
			if (value.epoch !== epoch()) { throw failure("session_changed"); }
		}
		async function exclusive(fn) {
			if (!locks) { throw failure("refresh_unavailable"); }
			const controller = new AbortController();
			const timer = setTimeout(() => controller.abort(), timeout);
			try {
				return await locks.request("gce.session.v2", { signal: controller.signal }, async () => {
					clearTimeout(timer);
					return fn();
				});
			} catch (error) {
				if (error.name === "AbortError") { throw failure("session_busy"); }
				throw error;
			} finally { clearTimeout(timer); }
		}
		async function post(path, body) {
			const controller = new AbortController();
			const timer = setTimeout(() => controller.abort(), timeout);
			try {
				const response = await transport("/api/v1/auth/" + path, {
					method: "POST", headers: { "Content-Type": "application/json" },
					body: JSON.stringify(body), signal: controller.signal,
				});
				const data = await response.json();
				return { ok: response.ok, status: response.status, data };
			} finally { clearTimeout(timer); }
		}
		function invalidate(expectedEpoch) {
			if (epoch() === expectedEpoch) { storage.setItem(epochKey, random()); }
		}
		function retire(value) {
			if (value && value.refresh) {
				// Whole-family logout also invalidates a child issued to a closed tab.
				void post("logout", { refresh_token: value.refresh }).catch(() => {});
			}
		}
		function published(expected) {
			// Lock ownership and another renderer's localStorage cache updates are
			// separate notifications. A released lock may still be followed by a
			// read of the old intent marker. Wait for visibility, never resend it.
			return new Promise((resolve, reject) => {
				let settled = false;
				const finish = (error, value) => {
					if (settled) { return; }
					settled = true;
					clearTimeout(timer);
					root.removeEventListener("storage", changed);
					if (error) { reject(error); } else { resolve(value); }
				};
				const inspect = () => {
					try {
						const value = read();
						if (!value || value.epoch !== expected.epoch) { finish(failure("session_changed")); }
						else if (value.status === "ready" && value.access !== expected.access) { finish(null, value); }
						else if (value.status !== "refreshing") { finish(failure("signin_required")); }
					} catch { finish(failure("signin_required")); }
				};
				const changed = event => {
					if (event.key === key || event.key === epochKey || event.key === null) { inspect(); }
				};
				const timer = setTimeout(() => {
					inspect(); // A queued/missed notification is not the state itself.
					finish(failure("signin_required"));
				}, timeout);
				root.addEventListener("storage", changed);
				// Subscribe BEFORE re-reading: ready may already have been published
				// and its notification delivered before we started waiting.
				inspect();
			});
		}
		async function refresh(expected) {
			return exclusive(async () => {
				const current = read(); // MUST read again after acquiring the lock.
				if (!expected || !current || current.epoch !== expected.epoch) { throw failure("session_changed"); }
				if (current.status !== "ready") {
					if (current.status === "refreshing") {
						try { return await published(expected); } catch (error) {
							invalidate(current.epoch); retire(current);
							throw error;
						}
					}
					invalidate(current.epoch); retire(current);
					throw failure("signin_required");
				}
				if (current.access !== expected.access) { return current; }
				// Durable intent: on tab death another owner cannot safely retry this
				// token. Web Locks releases automatically, this marker stays behind.
				save({ ...current, status: "refreshing" });
				try {
					const result = await post("refresh", { refresh_token: current.refresh });
					if (!result.ok || !result.data.access_token || !result.data.refresh_token) { throw failure("signin_required"); }
					const next = { epoch: current.epoch, status: "ready", access: result.data.access_token, refresh: result.data.refresh_token };
					save(next);
					return next;
				} catch (error) {
					invalidate(current.epoch); retire(current);
					throw failure("signin_required");
				}
			});
		}
		async function login(credentials) {
			const run = async () => {
				const previous = read();
				const generation = random();
				storage.setItem(epochKey, generation);
				retire(previous);
				const result = await post("login", credentials);
				if (epoch() !== generation) { if (result.ok) { retire({ refresh: result.data.refresh_token }); } throw failure("session_changed"); }
				if (result.ok) {
					if (!result.data.access_token || !result.data.refresh_token) { throw failure("signin_required"); }
					save({ epoch: generation, status: "ready", access: result.data.access_token, refresh: result.data.refresh_token });
				}
				return result;
			};
			// Without Web Locks there is deliberately NO automatic refresh. Fresh
			// login remains possible; the epoch also isolates concurrent logins.
			return locks ? exclusive(run) : run();
		}
		async function logout(expected) {
			const current = read();
			if (expected && (!current || current.epoch !== expected.epoch)) { return; }
			storage.setItem(epochKey, random()); // synchronous, never waits for refresh
			if (current && current.refresh) { try { await post("logout", { refresh_token: current.refresh }); } catch { /* local logout stands */ } }
		}
		// Legacy pairs have no epoch/atomicity and server rollout invalidates them.
		storage.removeItem("access_token"); storage.removeItem("refresh_token");
		return { read, refresh, login, logout, exclusive };
	}
	root.CloudSession = { create: createSession };
})(window);
