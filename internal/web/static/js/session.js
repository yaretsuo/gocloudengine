/* Same-origin refresh coordination. Credentials are kept out of localStorage and notifications. */
(function (root) {
	"use strict";
	const epochKey = "gce.session.epoch", lockName = "gce.session.v2";
	const failure = (code) => Object.assign(new Error(code), { code });

	function credentialStore() {
		let opening;
		function open() {
			if (!opening) {
				opening = new Promise((resolve, reject) => {
					const request = root.indexedDB.open("gce-auth", 1);
					request.onupgradeneeded = () => request.result.createObjectStore("session");
					request.onsuccess = () => resolve(request.result);
					request.onerror = () => reject(failure("credential_storage_unavailable"));
					request.onblocked = () => reject(failure("credential_storage_unavailable"));
				});
			}
			return opening;
		}
		async function transact(mode, operation) {
			const db = await open();
			return new Promise((resolve, reject) => {
				const tx = db.transaction("session", mode);
				const request = operation(tx.objectStore("session"));
				tx.oncomplete = () => resolve(request.result);
				tx.onabort = tx.onerror = () => reject(failure("credential_storage_unavailable"));
			});
		}
		return {
			get: epoch => transact("readonly", store => store.get(epoch)),
			set: value => transact("readwrite", store => store.put(value, value.epoch)),
			remove: epoch => transact("readwrite", store => store.delete(epoch)),
		};
	}

	function createSession(options = {}) {
		const storage = options.storage || root.localStorage;
		const records = options.records || credentialStore();
		const locks = options.locks === undefined ? root.navigator.locks : options.locks;
		const transport = options.fetch || root.fetch.bind(root);
		const timeout = options.timeout || 15000;
		const random = () => Array.from(root.crypto.getRandomValues(new Uint8Array(16)), value => value.toString(16).padStart(2, "0")).join("");
		const epoch = () => storage.getItem(epochKey);
		let cached, initializing;
		const read = () => cached && cached.epoch === epoch() ? cached : null;

		async function loadCurrent() {
			const generation = epoch();
			cached = generation ? await records.get(generation) : null;
			return read();
		}
		async function save(value) {
			if (value.epoch !== epoch()) { throw failure("session_changed"); }
			await records.set(value);
			if (value.epoch !== epoch()) {
				await records.remove(value.epoch);
				throw failure("session_changed");
			}
			cached = value;
		}
		async function exclusive(fn) {
			if (!locks) { throw failure("refresh_unavailable"); }
			const controller = new AbortController();
			const timer = setTimeout(() => controller.abort(), timeout);
			try {
				return await locks.request(lockName, { signal: controller.signal }, async () => {
					clearTimeout(timer);
					return fn();
				});
			} catch (error) {
				if (error.name === "AbortError") { throw failure("session_busy"); }
				throw error;
			} finally { clearTimeout(timer); }
		}
		function load() {
			if (!initializing) {
				const run = async () => {
					// Migrate the previous browser cache once under the refresh lock.
					// Unversioned legacy pairs are already invalidated by the server.
					let previous;
					try { previous = JSON.parse(storage.getItem(lockName)); } catch { /* invalid cache */ }
					storage.removeItem(lockName);
					storage.removeItem("access_token");
					storage.removeItem("refresh_token");
					const current = await loadCurrent();
					if (!current && previous?.epoch === epoch() && previous.access && previous.refresh) {
						await save(previous);
					}
					return read();
				};
				initializing = (locks ? exclusive(run) : run()).catch(() => null);
			}
			return initializing;
		}
		async function post(path, body) {
			const controller = new AbortController();
			const timer = setTimeout(() => controller.abort(), timeout);
			try {
				const response = await transport("/api/v1/auth/" + path, {
					method: "POST", headers: { "Content-Type": "application/json" },
					body: JSON.stringify(body), signal: controller.signal,
				});
				const data = response.status === 204 ? null : await response.json();
				return { ok: response.ok, status: response.status, data };
			} finally { clearTimeout(timer); }
		}
		async function retire(value) {
			if (!value) { return; }
			await Promise.allSettled([
				records.remove(value.epoch),
				post("logout", { refresh_token: value.refresh }),
			]);
		}
		async function refresh(expected) {
			await load();
			return exclusive(async () => {
				// IndexedDB's transaction completed before the other tab released
				// the Web Lock. Read the committed state under this lock.
				const current = await loadCurrent();
				if (!expected || !current || current.epoch !== expected.epoch) { throw failure("session_changed"); }
				try {
					if (current.status !== "ready") { throw failure("signin_required"); }
					if (current.access !== expected.access) { return current; }
					await save({ ...current, status: "refreshing" });
					const result = await post("refresh", { refresh_token: current.refresh });
					if (!result.ok || !result.data.access_token || !result.data.refresh_token) { throw failure("signin_required"); }
					const next = { epoch: current.epoch, status: "ready", access: result.data.access_token, refresh: result.data.refresh_token };
					await save(next);
					return next;
				} catch {
					if (epoch() === current.epoch) { storage.setItem(epochKey, random()); }
					void retire(current);
					throw failure("signin_required");
				}
			});
		}
		async function signIn(path, credentials) {
			await load();
			const run = async () => {
				const previous = await loadCurrent();
				const generation = random();
				storage.setItem(epochKey, generation);
				void retire(previous);
				const result = await post(path, credentials);
				if (result.ok) {
					const value = { epoch: generation, status: "ready", access: result.data.access_token, refresh: result.data.refresh_token };
					try {
						if (!value.access || !value.refresh) { throw failure("signin_required"); }
						await save(value);
					} catch (error) {
						void retire(value);
						throw error;
					}
				}
				if (epoch() !== generation) { throw failure("session_changed"); }
				return result;
			};
			return locks ? exclusive(run) : run();
		}
		async function discard(expected) {
			if (!expected || epoch() !== expected.epoch) { return; }
			storage.setItem(epochKey, random());
			cached = null;
			await records.remove(expected.epoch).catch(() => {});
		}
		async function logout(expected) {
			const current = read();
			if (expected && (!current || current.epoch !== expected.epoch)) { return; }
			const generation = epoch();
			storage.setItem(epochKey, random());
			cached = null;
			const value = current || (generation && await records.get(generation).catch(() => null));
			await retire(value);
		}
		return {
			read, load, refresh, logout, discard, exclusive, epoch,
			login: credentials => signIn("login", credentials),
			completePasswordChange: credentials => signIn("password/complete", credentials),
		};
	}

	root.CloudSession = { create: createSession };
})(window);
