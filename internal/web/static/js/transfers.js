"use strict";

const exactBytes = new Intl.NumberFormat("en");
const transferNumber = new Intl.NumberFormat("en", { maximumFractionDigits: 2 });
const transferUnits = ["B", "KiB", "MiB", "GiB", "TiB"];
let uploadRequest = null;

function transferSize(bytes) {
	let unit = 0;
	while (bytes >= 1024 && unit < transferUnits.length - 1) {
		bytes /= 1024;
		unit++;
	}
	return `${transferNumber.format(bytes)} ${transferUnits[unit]}`;
}

function startUpload(files, destination) {
	if (!files.length || !destination?.epoch || session.read()?.epoch !== destination.epoch) { return; }
	void uploadFiles(files, destination).catch(error => showStatus(`Upload failed: ${errorMessage(error)}`, true));
}

// XHR measures the actual multipart request body, including framing. FormData
// keeps the File as a browser-backed part and builds a new boundary per attempt.
function sendUpload(path, file, access, signal, transfer) {
	return new Promise((resolve, reject) => {
		const xhr = new XMLHttpRequest();
		const abort = () => xhr.abort();
		const finish = (callback, value) => {
			signal.removeEventListener("abort", abort);
			callback(value);
		};
		checkAbort(signal);
		let headers;
		xhr.onreadystatechange = () => {
			if (xhr.readyState === XMLHttpRequest.HEADERS_RECEIVED && xhr.status) {
				headers = { status: xhr.status, code: xhr.getResponseHeader("X-Upload-Error-Code") };
			}
		};
		xhr.upload.onprogress = event => transfer.measure(event);
		xhr.upload.onload = event => transfer.measure(event, true);
		xhr.onload = () => {
			const response = { ...headers, status: xhr.status, data: xhr.response };
			if (response.status === 401) { transfer.authRejected(); }
			finish(resolve, response);
		};
		xhr.onerror = xhr.ontimeout = () => {
			if (headers && uploadRejected(headers)) { finish(resolve, headers); }
			else { finish(reject, new Error("Upload connection was interrupted.")); }
		};
		xhr.onabort = () => finish(reject, abortError());
		xhr.open("POST", path);
		xhr.responseType = "json";
		if (access) { xhr.setRequestHeader("Authorization", `Bearer ${access}`); }
		const body = new FormData();
		body.append("file", file);
		signal.addEventListener("abort", abort, { once: true });
		try {
			xhr.send(body);
			transfer.started();
		} catch (error) {
			finish(reject, error);
		}
	});
}

function createTransfer(file, rows) {
	const row = document.createElement("li");
	row.className = "transfer-row";
	row.innerHTML = `
		<div class="transfer-line">
			<span class="transfer-name"></span>
			<span class="upload-result">Waiting</span>
		</div>
		<div class="transfer-bar" role="progressbar" aria-valuemin="0" aria-valuemax="100" hidden><span></span></div>
		<p class="transfer-measure muted"></p>`;
	const name = row.querySelector(".transfer-name");
	name.textContent = file.name;
	name.title = file.name;
	const result = row.querySelector(".upload-result");
	const progress = row.querySelector(".transfer-bar");
	progress.setAttribute("aria-label", `Bytes sent for ${file.name}`);
	const detail = row.querySelector(".transfer-measure");
	detail.textContent = `${transferSize(file.size)} file`;
	detail.title = `${exactBytes.format(file.size)} B file`;
	rows.appendChild(row);
	let loaded = 0;
	let total;
	let samples = [];
	let painted = -Infinity;
	let pending = false;
	let measured = false;
	let awaiting = false;
	let stallTimer;

	function render(rate = 0) {
		const percent = total ? Math.min(100, Math.floor(100 * loaded / total)) : null;
		if (percent !== null) {
			progress.setAttribute("aria-valuenow", String(percent));
			progress.firstElementChild.style.transform = `scaleX(${Math.min(1, loaded / total)})`;
		} else {
			progress.removeAttribute("aria-valuenow");
			progress.firstElementChild.style.transform = "scaleX(0)";
		}
		let text = percent === null ? `${transferSize(loaded)} sent`
			: `${transferSize(loaded)} / ${transferSize(total)} · ${percent}% sent`;
		detail.title = percent === null ? `${exactBytes.format(loaded)} B sent`
			: `${exactBytes.format(loaded)} / ${exactBytes.format(total)} B · ${percent}% sent`;
		if (rate > 0) {
			text += ` · ${transferSize(rate)}/s`;
			if (total && loaded < total) {
				const seconds = Math.ceil((total - loaded) / rate);
				text += seconds < 60 ? ` · ~${seconds} s left` : ` · ~${Math.ceil(seconds / 60)} min left`;
			}
		}
		detail.textContent = text;
	}

	function watchForStall() {
		clearTimeout(stallTimer);
		stallTimer = setTimeout(() => {
			if (!pending || awaiting) { return; }
			result.textContent = loaded ? "Waiting for upload progress…" : "Waiting to send…";
			samples = [];
			render();
		}, 5000);
	}

	return {
		get pending() { return pending; },
		started() {
			pending = true;
			loaded = 0;
			total = null;
			samples = [];
			painted = -Infinity;
			measured = false;
			awaiting = false;
			result.textContent = "Uploading…";
			progress.hidden = false;
			render();
			watchForStall();
		},
		measure(event, complete = false) {
			if (!pending) { return; }
			if (event.loaded > loaded && !awaiting) {
				if (result.textContent !== "Uploading…") { result.textContent = "Uploading…"; }
				watchForStall();
			}
			loaded = Math.max(loaded, event.loaded);
			total = event.lengthComputable && event.total > 0 ? event.total : total;
			complete ||= total > 0 && loaded >= total;
			measured = true;
			const now = performance.now();
			if (!complete && now - painted < 200) { return; }
			samples.push({ time: now, bytes: loaded });
			if (samples.length > 5) { samples.shift(); }
			const elapsed = now - samples[0].time;
			const rate = samples.length >= 3 && elapsed >= 400 ? (loaded - samples[0].bytes) * 1000 / elapsed : 0;
			painted = now;
			if (complete) {
				awaiting = true;
				clearTimeout(stallTimer);
				result.textContent = "Awaiting server confirmation";
			}
			render(complete ? 0 : rate);
		},
		authRejected() {
			clearTimeout(stallTimer);
			pending = false;
			result.textContent = "Checking session…";
			render();
		},
		finish(status, tone) {
			clearTimeout(stallTimer);
			pending = false;
			result.textContent = status;
			result.classList.toggle("error", tone === "error");
			result.classList.toggle("is-success", tone === "success");
			if (measured) { render(); }
		},
	};
}

async function uploadFiles(files, { folderId, name: destination, epoch }) {
	if (uploadRequest) { showStatus("An upload is already running.", true); return; }
	const controller = new AbortController();
	const panel = document.getElementById("upload-panel");
	const list = document.getElementById("upload-results");
	const summary = document.getElementById("upload-summary");
	const warning = document.getElementById("upload-warning");
	const cancel = document.getElementById("upload-cancel");
	const dismiss = document.getElementById("upload-dismiss");
	const rows = document.createDocumentFragment();
	const results = files.map(file => createTransfer(file, rows));
	list.replaceChildren(rows);
	panel.hidden = false;
	setTransfersExpanded(true);
	warning.hidden = true;
	cancel.hidden = false;
	dismiss.hidden = true;
	uploadRequest = controller;
	activeTransfers.add(controller);
	let attempted = 0;
	let uploaded = 0;
	let unknown = false;
	const query = new URLSearchParams({ folder_id: folderId || "" });
	const path = `/api/v1/files?${query}`;
	try {
		summary.textContent = "Checking the server upload limit…";
		const settings = await api("/api/v1/files/upload-limits", { signal: controller.signal, cache: "no-store" });
		const limit = settings.data?.max_file_bytes;
		if (!settings.ok || !Number.isSafeInteger(limit) || limit < 1) {
			throw new Error("Could not check the server upload limit.");
		}
		if (!settings.data.enabled) { throw new Error("The server has disabled uploads."); }
		for (const file of files) {
			if (controller.signal.aborted || session.read()?.epoch !== epoch) { break; }
			const transfer = results[attempted++];
			if (file.size > limit) {
				transfer.finish(`Failed. File exceeds the server limit of ${transferSize(limit)}.`, "error");
				continue;
			}
			summary.textContent = `Uploading ${attempted} of ${files.length} to ${destination}…`;
			let res;
			try {
				res = await authenticatedRequest(path, controller.signal, true, access =>
					sendUpload(path, file, access, controller.signal, transfer));
				if (res.status === 201 && res.data?.id) {
					uploaded++;
					transfer.finish("Uploaded", "success");
					continue;
				}
				if (uploadRejected(res)) {
					transfer.finish(`Failed. ${uploadRejectionMessage(res)}`, "error");
					break;
				}
			} catch {
				if (!transfer.pending) {
					transfer.finish(controller.signal.aborted ? "Cancelled" : "Could not start upload", "error");
					break;
				}
			}
			unknown = true;
			const context = res?.status === 503 ? " · server unavailable (503)"
				: res?.status === 408 ? " · server timeout (408)" : "";
			transfer.finish(`Result unknown${context}`, "error");
			break;
		}
	} catch (error) {
		const transfer = results[attempted++];
		transfer?.finish(controller.signal.aborted ? "Cancelled" : `Failed. ${errorMessage(error)}`, "error");
	} finally {
		for (const transfer of results.slice(attempted)) { transfer.finish("Not started"); }
		const stopped = controller.signal.aborted ? "Upload stopped. " : "";
		summary.textContent = `${stopped}${uploaded} of ${files.length} uploaded to ${destination}.`;
		warning.hidden = !unknown;
		const focused = document.activeElement === cancel;
		cancel.hidden = true;
		dismiss.hidden = false;
		if (focused) { dismiss.focus({ preventScroll: true }); }
		activeTransfers.delete(controller);
		uploadRequest = null;
	}
	if ((uploaded || unknown) && session.read()?.epoch === epoch) {
		void reloadListing("file", folderId, true);
		void loadProfile();
	}
}

function uploadRejected(response) {
	if (response.status === 413) { return true; }
	const code = response.data?.error?.code ?? response.code;
	if (typeof code !== "string") { return false; }
	if (response.status === 503) {
		return code === "upload_unavailable" || code === "upload_capacity" || code.startsWith("resource_");
	}
	return response.status >= 400 && response.status < 500 && response.status !== 408;
}

function uploadRejectionMessage(response) {
	const error = response.data?.error;
	if (error?.message) { return error.message; }
	if (response.code === "quota_exceeded") { return "Storage quota exceeded (HTTP 413)."; }
	if (response.status === 413) { return "The server rejected the upload size (HTTP 413)."; }
	if (response.code === "upload_capacity") { return "The upload journal is at capacity (HTTP 503)."; }
	if (response.code === "resource_staging") { return "Staging capacity is unavailable (HTTP 503)."; }
	return `The server rejected the upload (HTTP ${response.status}).`;
}

function setTransfersExpanded(expanded) {
	const toggle = document.getElementById("upload-toggle");
	const details = document.getElementById("upload-details");
	toggle.setAttribute("aria-expanded", String(expanded));
	toggle.setAttribute("aria-label", expanded ? "Collapse transfers" : "Expand transfers");
	details.inert = !expanded;
	details.hidden = !expanded;
}

function bindTransfers() {
	const toggle = document.getElementById("upload-toggle");
	toggle.addEventListener("click", () => setTransfersExpanded(toggle.getAttribute("aria-expanded") !== "true"));
	document.getElementById("upload-cancel").addEventListener("click", () => {
		if (!uploadRequest || uploadRequest.signal.aborted) { return; }
		document.getElementById("upload-summary").textContent = "Stopping upload…";
		uploadRequest.abort();
	});
	document.getElementById("upload-dismiss").addEventListener("click", () => {
		document.getElementById("upload-panel").hidden = true;
		focusCurrentView();
		document.getElementById("upload-results").replaceChildren();
	});
}
