"use strict";

const transferPath = "/api/v1/upload-sessions";
const transferID = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;
const transfers = [];
let runningTransfer = null;
let transferOwner = null;

function transferSize(bytes) {
	return StorageMetrics.formatBytes(StorageMetrics.byteCount(bytes)).text;
}

function transferETA(seconds) {
	if (seconds < 60) { return `${seconds}s`; }
	const minutes = Math.ceil(seconds / 60);
	if (minutes < 60) { return `${minutes}m`; }
	const hours = Math.floor(minutes / 60);
	if (hours < 24) { return [`${hours}h`, minutes % 60 && `${minutes % 60}m`].filter(Boolean).join(" "); }
	const roundedHours = Math.ceil(minutes / 60);
	return [`${Math.floor(roundedHours / 24)}d`, roundedHours % 24 && `${roundedHours % 24}h`].filter(Boolean).join(" ");
}

function newUploadRequestID() {
	const bytes = crypto.getRandomValues(new Uint8Array(16));
	bytes[6] = (bytes[6] & 15) | 64;
	bytes[8] = (bytes[8] & 63) | 128;
	const hex = [...bytes].map(value => value.toString(16).padStart(2, "0")).join("");
	return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}

function savedTransfers(owner) {
	try {
		const value = JSON.parse(localStorage.getItem(`gce.upload-sessions.${owner}`));
		return Array.isArray(value) ? value.filter(id => typeof id === "string" && transferID.test(id)).slice(0, 100) : [];
	} catch { return []; }
}

function rememberTransfer(transfer, active) {
	if (!transferOwner || !transfer.remote || transfer.epoch !== session.read()?.epoch) { return; }
	const key = `gce.upload-sessions.${transferOwner}`;
	const ids = savedTransfers(transferOwner).filter(id => id !== transfer.remote.id);
	if (active) { ids.unshift(transfer.remote.id); }
	try {
		if (ids.length) { localStorage.setItem(key, JSON.stringify(ids.slice(0, 100))); }
		else { localStorage.removeItem(key); }
	} catch { /* Still discoverable from the account's server-side session list. */ }
}

function transferError(code, message, status = 0) {
	return Object.assign(new Error(message), { code, status });
}

function uploadErrorMessage(code, fallback = "The server could not confirm the upload.") {
	const messages = {
		payload_too_large: "The file exceeds the server's upload limit.",
		quota_exceeded: "The account does not have enough quota for this file.",
		resource_disk: "The server does not have enough free disk space.",
		resource_inodes: "The server does not have enough free filesystem inodes.",
		resource_staging: "The server does not have enough staging capacity for this file.",
		resource_uploads_user: "Your account has too many active transfers.",
		resource_uploads_global: "The server has too many active transfers.",
		upload_capacity: "The server's upload journal is full.",
		upload_unavailable: "The server has disabled uploads.",
		upload_integrity: "The server could not verify the saved upload bytes.",
		verify_timeout: "Server verification reached its time limit.",
		not_found: "The upload session or destination is no longer available.",
	};
	return messages[code] || fallback;
}

function responseError(response) {
	const code = response.data?.error?.code ?? response.code;
	return transferError(code, uploadErrorMessage(code, response.data?.error?.message || `Upload request failed (HTTP ${response.status}).`), response.status);
}

function canRetry(error) {
	return !error.status && (error instanceof TypeError || ["network", "TimeoutError", "AbortError"].includes(error.code || error.name)) ||
		[408, 429, 500, 502, 504].includes(error.status) ||
		(error.status === 503 && !error.code) ||
		["upload_busy", "upload_offset", "resource_uploads_global", "resource_uploads_user"].includes(error.code);
}

function transferDelay(ms, signal) {
	return new Promise((resolve, reject) => {
		checkAbort(signal);
		const abort = () => { clearTimeout(timer); reject(abortError()); };
		const timer = setTimeout(() => {
			signal.removeEventListener("abort", abort);
			resolve();
		}, ms);
		signal.addEventListener("abort", abort, { once: true });
	});
}

function waitForConnection(signal) {
	if (navigator.onLine !== false) { return Promise.resolve(); }
	return new Promise((resolve, reject) => {
		checkAbort(signal);
		const finish = (error) => {
			window.removeEventListener("online", connected);
			signal.removeEventListener("abort", aborted);
			if (error) { reject(error); } else { resolve(); }
		};
		const connected = () => finish();
		const aborted = () => finish(abortError());
		window.addEventListener("online", connected, { once: true });
		signal.addEventListener("abort", aborted, { once: true });
		if (navigator.onLine !== false) { connected(); }
	});
}

async function retryTransfer(transfer, signal, attempt) {
	for (let tries = 0; ; tries++) {
		checkAbort(signal);
		if (session.read()?.epoch !== transfer.epoch) { throw abortError(); }
		if (navigator.onLine === false) {
			updateTransfer(transfer, "working", "Reconnecting…");
			await waitForConnection(signal);
		}
		try { return await attempt(tries); }
		catch (error) {
			checkAbort(signal);
			if (!canRetry(error) || tries === 5) { throw error; }
			updateTransfer(transfer, "working", navigator.onLine === false ? "Reconnecting…" : "Retrying…");
			await transferDelay(Math.max(error.status === 429 ? 2000 : 0, Math.min(8000, 500 * (2 ** tries))), signal);
		}
	}
}

async function uploadJSON(path, signal, options = {}) {
	const response = await api(path, { ...options, signal: AbortSignal.any([signal, AbortSignal.timeout(25000)]), cache: "no-store" });
	if (!response.ok) { throw responseError(response); }
	return response.data;
}

function validSession(remote) {
	return remote && transferID.test(remote.id) && typeof remote.name === "string" &&
		Number.isSafeInteger(remote.size) && remote.size >= 0 &&
		Number.isSafeInteger(remote.confirmed_bytes) && remote.confirmed_bytes >= 0 && remote.confirmed_bytes <= remote.size &&
		Number.isSafeInteger(remote.chunk_bytes) && remote.chunk_bytes >= 1 && remote.chunk_bytes <= 64 * 1024 ** 2 &&
		/^[0-9a-f]{64}$/.test(remote.prefix_sha256);
}

function acceptSession(transfer, remote) {
	if (!validSession(remote) || (transfer.remote && transfer.remote.id !== remote.id) || transfer.size !== remote.size) {
		throw transferError("invalid_session", "The server returned an invalid upload session.");
	}
	transfer.remote = remote;
	transfer.sent = 0;
	transfer.rate = 0;
	rememberTransfer(transfer, !["aborted", "committed", "expired"].includes(remote.state));
	renderTransfer(transfer);
	return remote;
}

function currentUploadPath(transfer) {
	return `${transferPath}/${transfer.remote.id}`;
}

function applyUploadOutcome(transfer, remote) {
	switch (remote.state) {
	case "committed":
		updateTransfer(transfer, "complete", remote.published_name && remote.published_name !== transfer.name
			? `Uploaded as ${remote.published_name}` : "Uploaded");
		transfer.file = null;
		if (baseView === "home" && transfer.folderId === null) { void loadHomeFiles(); }
		else { void reloadListing("file", transfer.folderId, true); }
		void loadProfile();
		return true;
	case "aborted":
	case "expired":
		updateTransfer(transfer, "closed", remote.state === "expired" || remote.failure_code === "expired" ? "Session expired" : "Cancelled");
		transfer.file = null;
		return true;
	default:
		return false;
	}
}

async function verifySelectedPrefix(transfer, remote, signal) {
	const file = transfer.file;
	if (!file || file.size !== remote.size) {
		throw transferError("wrong_file", "Choose the original file with the same size.");
	}
	if (transfer.verified?.confirmed_bytes === remote.confirmed_bytes && transfer.verified.prefix_sha256 === remote.prefix_sha256) { return; }
	if (!remote.confirmed_bytes) {
		transfer.verified = remote;
		return;
	}
	if (!crypto.subtle) {
		throw transferError("wrong_file", "File verification requires HTTPS or localhost.");
	}
	updateTransfer(transfer, "working", "Checking the selected file…");
	const previous = transfer.verified?.confirmed_bytes < remote.confirmed_bytes ? transfer.verified : null;
	let offset = previous?.confirmed_bytes || 0;
	const hex = previous?.prefix_sha256 || "00".repeat(32);
	let chain = Uint8Array.from(hex.match(/../g), byte => parseInt(byte, 16));
	while (offset < remote.confirmed_bytes) {
		checkAbort(signal);
		const end = Math.min(offset + remote.chunk_bytes, remote.confirmed_bytes);
		const bytes = await file.slice(offset, end).arrayBuffer();
		checkAbort(signal);
		const part = await crypto.subtle.digest("SHA-256", bytes);
		const pair = new Uint8Array(64);
		pair.set(chain);
		pair.set(new Uint8Array(part), 32);
		chain = new Uint8Array(await crypto.subtle.digest("SHA-256", pair));
		offset = end;
	}
	checkAbort(signal);
	if ([...chain].map(byte => byte.toString(16).padStart(2, "0")).join("") !== remote.prefix_sha256) {
		throw transferError("wrong_file", "The selected file differs from the bytes already saved.");
	}
	transfer.verified = remote;
}

function putUploadPart(path, part, access, signal, transfer, measurement) {
	return new Promise((resolve, reject) => {
		checkAbort(signal);
		const xhr = new XMLHttpRequest();
		const abort = () => xhr.abort();
		const finish = (fn, value) => {
			signal.removeEventListener("abort", abort);
			fn(value);
		};
		let headers;
		const started = performance.now();
		let painted = started - 200;
		let uploadDuration = 0;
		xhr.onreadystatechange = () => {
			if (xhr.readyState === XMLHttpRequest.HEADERS_RECEIVED && xhr.status) {
				headers = { status: xhr.status, code: xhr.getResponseHeader("X-Upload-Error-Code") };
			}
		};
		const measure = (event, done) => {
			if (signal.aborted) { return; }
			const time = performance.now();
			if (done) { uploadDuration = time - started; }
			transfer.sent = done ? part.size : Math.min(part.size, event.loaded);
			if (done || time - painted >= 150) {
				painted = time;
				const duration = measurement.duration + time - started;
				const bytes = measurement.bytes + transfer.sent;
				transfer.rate = duration >= 300 && transfer.sent > 0 ? bytes * 1000 / duration : 0;
				updateTransfer(transfer, "working", transfer.sent === part.size ? "Awaiting server confirmation" : "Uploading…", true);
			}
		};
		xhr.upload.onprogress = event => measure(event, false);
		xhr.upload.onload = event => measure(event, true);
		const interrupted = () => {
			if (headers?.status >= 400) { finish(resolve, headers); }
			else { finish(reject, transferError("network", "The upload connection was interrupted.")); }
		};
		xhr.onload = () => {
			// Carry samples across confirmed parts, excluding server wait and retries.
			if (xhr.status === 200 && xhr.response && uploadDuration > 0 && !signal.aborted) {
				measurement.bytes += part.size;
				measurement.duration += uploadDuration;
			}
			if (xhr.status === 0) { interrupted(); }
			else { finish(resolve, { ...headers, status: xhr.status, data: xhr.response }); }
		};
		xhr.onerror = xhr.ontimeout = interrupted;
		xhr.onabort = () => finish(reject, abortError());
		xhr.open("PUT", path);
		xhr.responseType = "json";
		xhr.timeout = Math.min(2147483647, (transfer.remote.part_timeout_ms || 900000) + 5000);
		xhr.setRequestHeader("Content-Type", "application/octet-stream");
		if (access) { xhr.setRequestHeader("Authorization", `Bearer ${access}`); }
		signal.addEventListener("abort", abort, { once: true });
		try { xhr.send(part); }
		catch (error) { finish(reject, error); }
	});
}

async function sendNextPart(transfer, signal, measurement) {
	return retryTransfer(transfer, signal, async (tries) => {
		if (tries) {
			const recovered = acceptSession(transfer, await uploadJSON(currentUploadPath(transfer), signal));
			if (applyUploadOutcome(transfer, recovered)) { return recovered; }
			if (recovered.state === "verifying") { return recovered; }
			await verifySelectedPrefix(transfer, recovered, signal);
		}
		const { size, chunk_bytes: chunk, confirmed_bytes: start } = transfer.remote;
		if (start === size) { return transfer.remote; }
		const end = Math.min(size, start + chunk);
		const path = `${currentUploadPath(transfer)}/parts/${start}`;
		updateTransfer(transfer, "working", "Uploading…");
		const response = await authenticatedRequest(path, signal, true, access => {
			transfer.sent = 0;
			transfer.rate = 0;
			return putUploadPart(path, transfer.file.slice(start, end), access, signal, transfer, measurement);
		});
		if (response.status !== 200 || !response.data) { throw responseError(response); }
		const remote = acceptSession(transfer, response.data);
		if (applyUploadOutcome(transfer, remote)) { return remote; }
		// A successful PUT validated this exact range, including for a replay.
		if (remote.confirmed_bytes === end) { transfer.verified = remote; }
		else { await verifySelectedPrefix(transfer, remote, signal); }
		return remote;
	});
}

// New file never automatically replays an uncertain POST. Resolve by the
// existing request/session identity, including on an explicit Resume.
async function confirmNewFile(transfer, path, signal, options) {
	if (options) {
		try { return await uploadJSON(path, signal, options); }
		catch (error) {
			checkAbort(signal);
			const rejected = error.status && error.status < 500 && error.status !== 408;
			if (rejected || error.code?.startsWith("resource_") || ["upload_capacity", "upload_unavailable"].includes(error.code)) {
				if (!transfer.remote) { transfer.createAttempted = false; }
				throw error;
			}
		}
	}
	const lookup = transfer.remote ? currentUploadPath(transfer) : `${transferPath}/requests/${transfer.requestID}`;
	try {
		const state = await uploadJSON(lookup, signal);
		if (!transfer.remote || state.finalize_error || ["verifying", "committed", "aborted", "expired"].includes(state.state)) { return state; }
	} catch { checkAbort(signal); }
	throw transferError("unconfirmed", "Creation unconfirmed. Resume to check the same upload.");
}

async function finalizeTransfer(transfer, remote, signal) {
	const base = currentUploadPath(transfer);
	let submissions = 0;
	for (let polls = 0; ; polls++) {
		updateTransfer(transfer, "working", "Verifying on server…");
		if (remote.state !== "verifying") {
			if (submissions && remote.finalize_error) {
				throw transferError(remote.finalize_error, uploadErrorMessage(remote.finalize_error, "Server verification failed. Resume to retry."));
			}
			if (submissions === 6) {
				throw transferError("verify_retry_limit", "Verification is still unconfirmed. Resume to check the same upload.");
			}
			if (transfer.newFile && submissions) {
				throw transferError("unconfirmed", "Creation unconfirmed. Resume to check the same upload.");
			}
			const path = `${base}/finalize`;
			remote = acceptSession(transfer, transfer.newFile
				? await confirmNewFile(transfer, path, signal, { method: "POST" })
				: await retryTransfer(transfer, signal, () => uploadJSON(path, signal, { method: "POST" })));
			submissions++;
			if (applyUploadOutcome(transfer, remote)) { return; }
		}
		await transferDelay(Math.min(5000, 1000 + polls * 250), signal);
		remote = acceptSession(transfer, await retryTransfer(transfer, signal, () => uploadJSON(base, signal)));
		if (applyUploadOutcome(transfer, remote)) { return; }
	}
}

async function runTransfer(transfer, signal) {
	const remote = acceptSession(transfer, await retryTransfer(transfer, signal, async () => {
		if (transfer.remote) { return uploadJSON(currentUploadPath(transfer), signal); }
		updateTransfer(transfer, "working", "Creating upload session…");
		const lookup = transfer.newFile && transfer.createAttempted;
		transfer.createAttempted = true;
		const options = {
			method: "POST", body: JSON.stringify({ request_id: transfer.requestID, name: transfer.name, size: transfer.size, folder_id: transfer.folderId }),
		};
		if (transfer.newFile) { return confirmNewFile(transfer, transferPath, signal, lookup ? null : options); }
		return uploadJSON(transferPath, signal, options);
	}));
	if (applyUploadOutcome(transfer, remote)) { return; }
	if (transfer.file || remote.confirmed_bytes < remote.size) {
		await verifySelectedPrefix(transfer, remote, signal);
	}
	if (remote.confirmed_bytes < remote.size) {
		const measurement = { bytes: 0, duration: 0 };
		while (transfer.remote.confirmed_bytes < transfer.size) {
			const state = await sendNextPart(transfer, signal, measurement);
			if (["complete", "closed"].includes(transfer.phase)) { return; }
			if (state.state === "verifying") { break; }
		}
	}
	await finalizeTransfer(transfer, transfer.remote, signal);
}

function pumpTransfers() {
	if (runningTransfer) { return; }
	const transfer = transfers.find(t => t.phase === "queued" && t.epoch === session.read()?.epoch);
	if (!transfer) { return; }
	runningTransfer = transfer;
	const controller = new AbortController();
	transfer.controller = controller;
	activeTransfers.add(controller);
	void runTransfer(transfer, controller.signal).catch(error => {
		if (transfer.action === "cancel") { return; }
		if (controller.signal.aborted) {
			updateTransfer(transfer, "paused", "Paused");
			return;
		}
		if (error.code === "wrong_file" || error.code === "part_conflict") {
			transfer.file = null;
			transfer.verified = null;
		}
		if (!transfer.remote && error.status && !canRetry(error)) { transfer.createAttempted = false; }
		updateTransfer(transfer, "failed", errorMessage(error));
	}).finally(() => {
		activeTransfers.delete(controller);
		transfer.controller = null;
		runningTransfer = null;
		if (transfer.action === "cancel") { void cancelTransfer(transfer); }
		pumpTransfers();
	});
}

async function cancelTransfer(transfer) {
	transfer.action = "cancel";
	if (transfer.controller) {
		transfer.controller.abort();
		updateTransfer(transfer, "cancelling", "Cancelling…");
		return;
	}
	updateTransfer(transfer, "cancelling", "Cancelling…");
	const controller = new AbortController();
	transfer.controller = controller;
	activeTransfers.add(controller);
	try {
		if (!transfer.remote && transfer.createAttempted) {
			try {
				acceptSession(transfer, await retryTransfer(transfer, controller.signal, () => uploadJSON(
					`${transferPath}/requests/${transfer.requestID}`, controller.signal)));
			} catch (error) {
				if (error.status !== 404) { throw error; }
			}
		}
		if (transfer.remote) {
			const result = await retryTransfer(transfer, controller.signal, () => uploadJSON(currentUploadPath(transfer), controller.signal, { method: "DELETE" }));
			applyUploadOutcome(transfer, acceptSession(transfer, result));
		} else {
			updateTransfer(transfer, "closed", "Cancelled");
			transfer.file = null;
		}
	} catch (error) {
		updateTransfer(transfer, "failed", errorMessage(error));
	} finally {
		transfer.action = null;
		transfer.controller = null;
		activeTransfers.delete(controller);
	}
}

function renderTransfer(transfer) {
	const confirmed = transfer.remote?.confirmed_bytes ?? 0;
	const total = StorageMetrics.byteCount(transfer.size);
	const sent = total === null ? 0 : Math.min(transfer.size, confirmed + transfer.sent);
	const pct = transfer.phase === "complete" || (total > 0n && sent === transfer.size) ? 100
		: total > 0n ? Math.min(99, Math.floor(100 * sent / transfer.size)) : 0;
	const bar = transfer.progress;
	const value = String(pct);
	if (bar.getAttribute("aria-valuenow") !== value) {
		bar.setAttribute("aria-valuenow", value);
		bar.firstElementChild.style.width = `${pct}%`;
	}
	let detail = `${transferSize(confirmed)} confirmed of ${transferSize(transfer.size)} · ${pct}%`;
	if (sent > confirmed) { detail += ` · ${transferSize(sent)} sent`; }
	if (transfer.rate > 0 && sent < transfer.size) {
		const rate = Math.round(transfer.rate);
		const seconds = Math.ceil((transfer.size - sent) / transfer.rate);
		if (Number.isSafeInteger(rate)) { detail += ` · ${transferSize(rate)}/s`; }
		if (Number.isSafeInteger(seconds) && seconds > 0) { detail += ` · ~${transferETA(seconds)} left`; }
	}
	if (transfer.detail.textContent !== detail) { transfer.detail.textContent = detail; }

	const { integers } = StorageMetrics;
	const exact = total === null ? "" : `${integers.format(confirmed)} of ${integers.format(total)} bytes confirmed`;
	if (transfer.detail.title !== exact) {
		transfer.detail.title = exact;
		transfer.exact.textContent = exact;
	}
}

function finishedTransfer(transfer) {
	return ["complete", "closed"].includes(transfer.phase) ||
		(transfer.phase === "failed" && !transfer.remote && !transfer.createAttempted);
}

function updateTransfer(transfer, phase, message, progress = false) {
	if (progress && transfer.phase === phase) {
		if (transfer.result.textContent !== message) { transfer.result.textContent = message; }
		renderTransfer(transfer);
		return;
	}
	transfer.phase = phase;
	if (!progress) {
		transfer.sent = 0;
		transfer.rate = 0;
	}
	if (transfer.result.textContent !== message) { transfer.result.textContent = message; }
	transfer.result.classList.toggle("error", phase === "failed");
	transfer.result.classList.toggle("is-success", phase === "complete");
	transfer.pause.hidden = phase !== "working" || transfer.action === "cancel";
	transfer.resume.hidden = !["paused", "failed"].includes(phase);
	transfer.cancel.hidden = ["complete", "closed", "cancelling"].includes(phase);
	document.getElementById("upload-dismiss").hidden = transfers.some(t => !finishedTransfer(t));
	const uploaded = transfers.filter(t => t.phase === "complete").length;
	const summary = document.getElementById("upload-summary");
	const destination = transfers[0]?.destination;
	const target = destination && transfers.every(t => t.destination === destination) ? ` to ${destination}` : "";
	const text = `${uploaded} of ${transfers.length} uploaded${target}`;
	if (summary.textContent !== text) { summary.textContent = summary.title = text; }
	renderHomeTransfers();
	renderTransfer(transfer);
	if (phase === "complete" && uploaded === transfers.length) { setTransfersExpanded(false); }
}

function createTransfer({ file, remote, folderId, destination, epoch }) {
	const transfer = { file, remote, folderId, destination, epoch, requestID: newUploadRequestID(),
		name: file?.name ?? remote.name, size: file?.size ?? remote.size, sent: 0, rate: 0 };
	const row = document.createElement("li");
	row.className = "transfer-row";
	row.innerHTML = `
		<div class="transfer-line">
			<span class="transfer-name"></span>
			<span class="upload-result" role="status"></span>
		</div>
		<div class="transfer-bar" role="progressbar" aria-valuemin="0" aria-valuemax="100"><span></span></div>
		<p class="transfer-measure muted"></p>
		<details class="transfer-exact muted">
			<summary>Exact bytes</summary>
			<p></p>
		</details>
		<div class="transfer-actions">
			<button class="btn btn-secondary" type="button" data-action="pause" hidden>Pause</button>
			<button class="btn btn-secondary" type="button" data-action="resume" hidden>Resume</button>
			<button class="btn btn-secondary" type="button" data-action="cancel" hidden>Cancel</button>
			<input type="file" hidden>
		</div>`;
	const name = row.querySelector(".transfer-name");
	name.textContent = name.title = transfer.name;
	transfer.result = row.querySelector(".upload-result");
	transfer.progress = row.querySelector(".transfer-bar");
	transfer.progress.setAttribute("aria-label", `Transfer progress for ${transfer.name}`);
	transfer.detail = row.querySelector(".transfer-measure");
	transfer.exact = row.querySelector(".transfer-exact p");
	transfer.exact.parentElement.hidden = StorageMetrics.byteCount(transfer.size) === null;
	for (const action of ["pause", "resume", "cancel"]) {
		transfer[action] = row.querySelector(`[data-action="${action}"]`);
	}
	const picker = row.querySelector("input");
	const enqueue = () => {
		transfer.action = null;
		updateTransfer(transfer, "queued", "Waiting");
		pumpTransfers();
	};
	picker.addEventListener("change", () => {
		const selected = picker.files[0];
		picker.value = "";
		if (!selected) { return; }
		transfer.file = selected;
		transfer.verified = null;
		enqueue();
	});
	transfer.pause.addEventListener("click", () => {
		transfer.controller?.abort();
		updateTransfer(transfer, "paused", "Paused");
		transfer.resume.focus({ preventScroll: true });
	});
	transfer.resume.addEventListener("click", () => {
		if (transfer.controller) { return; }
		if (!transfer.file && transfer.remote?.confirmed_bytes !== transfer.size) { picker.click(); }
		else { enqueue(); }
	});
	transfer.cancel.addEventListener("click", () => { void cancelTransfer(transfer); });
	transfers.push(transfer);
	document.getElementById("upload-results").append(row);
	return transfer;
}

function showTransfers() {
	document.getElementById("upload-panel").hidden = false;
	setTransfersExpanded(true);
}

function startUpload(files, destination, newFile = false) {
	if (!files.length || !destination?.epoch || session.read()?.epoch !== destination.epoch) { return; }
	for (let i = transfers.length - 1; i >= 0; i--) {
		if (!finishedTransfer(transfers[i])) { continue; }
		transfers[i].result.closest(".transfer-row").remove();
		transfers.splice(i, 1);
	}
	showTransfers();
	for (const file of files) {
		const transfer = createTransfer({ file, folderId: destination.folderId, destination: destination.name, epoch: destination.epoch });
		transfer.newFile = newFile;
		if (!Number.isSafeInteger(file.size)) { updateTransfer(transfer, "failed", "This browser cannot address all bytes of the file."); }
		else { updateTransfer(transfer, "queued", "Waiting"); }
	}
	pumpTransfers();
}

async function restoreTransfers(owner, epoch) {
	if (!transferID.test(owner) || !epoch) { return false; }
	transferOwner = owner;
	const signal = AbortSignal.timeout(30000);
	const show = (remote) => {
		if (!validSession(remote) || session.read()?.epoch !== epoch || transfers.some(t => t.remote?.id === remote.id)) { return; }
		if (document.getElementById("upload-panel").hidden) {
			showTransfers();
			if (baseView === "home") { setTransfersExpanded(false); }
		}
		const transfer = createTransfer({ remote, folderId: remote.folder_id, epoch });
		if (!applyUploadOutcome(transfer, remote)) {
			const ready = remote.confirmed_bytes === remote.size;
			updateTransfer(transfer, "paused", ready ? "Ready for server verification" : "Paused · select the original file to resume");
		}
		rememberTransfer(transfer, !["complete", "closed"].includes(transfer.phase));
	};
	try {
		const active = await uploadJSON(transferPath, signal);
		for (const remote of active) { show(remote); }
		let restored = true;
		for (const id of savedTransfers(owner)) {
			if (transfers.some(t => t.remote?.id === id)) { continue; }
			try { show(await uploadJSON(`${transferPath}/${id}`, signal)); }
			catch (error) {
				if (error.status === 404) { rememberTransfer({ epoch, remote: { id } }, false); }
				else { restored = false; }
			}
		}
		return restored;
	} catch { return false; }
}

function setTransfersExpanded(expanded) {
	const toggle = document.getElementById("upload-toggle");
	const details = document.getElementById("upload-details");
	toggle.setAttribute("aria-expanded", String(expanded));
	toggle.setAttribute("aria-label", expanded ? "Collapse transfers" : "Expand transfers");
	if (!expanded && details.contains(document.activeElement)) { toggle.focus(); }
	details.inert = !expanded;
	details.hidden = !expanded;
}

function bindTransfers() {
	const toggle = document.getElementById("upload-toggle");
	toggle.addEventListener("click", () => setTransfersExpanded(toggle.getAttribute("aria-expanded") !== "true"));
	document.getElementById("upload-dismiss").addEventListener("click", () => {
		if (transfers.some(transfer => !finishedTransfer(transfer))) { return; }
		document.getElementById("upload-panel").hidden = true;
		focusCurrentView();
		document.getElementById("upload-results").replaceChildren();
		transfers.length = 0;
	});
}
