// gocloudengine web UI: vanilla JS, talks to the JSON API with the Bearer
// access token kept in localStorage.

const TOKEN_KEY = "access_token";
const REFRESH_KEY = "refresh_token";

let currentFolderId = null; // null = root

function getToken() { return localStorage.getItem(TOKEN_KEY); }
function getRefreshToken() { return localStorage.getItem(REFRESH_KEY); }
function setSession(accessToken, refreshToken) {
	localStorage.setItem(TOKEN_KEY, accessToken);
	localStorage.setItem(REFRESH_KEY, refreshToken);
}
function clearSession() {
	localStorage.removeItem(TOKEN_KEY);
	localStorage.removeItem(REFRESH_KEY);
}

async function api(path, options = {}) {
	const token = getToken();
	const headers = { Authorization: `Bearer ${token}` };
	if (options.body instanceof FormData) {
		// Let the browser set the multipart boundary.
	} else {
		headers["Content-Type"] = "application/json";
	}
	const res = await fetch(path, { ...options, headers });
	let data = null;
	const text = await res.text();
	if (text) { try { data = JSON.parse(text); } catch { /* non-JSON body */ } }
	return { status: res.status, ok: res.ok, data };
}

function errorMessage(err) {
	if (err && err.error && err.error.message) { return err.error.message; }
	if (err && err.message) { return err.message; }
	return "Something went wrong";
}

function showStatus(msg, isError) {
	const el = document.getElementById("status");
	if (!el) { return; }
	el.textContent = msg;
	el.classList.toggle("error", !!isError);
	el.hidden = false;
}

/* ---------------- login ---------------- */

async function handleLogin(e) {
	e.preventDefault();
	const errorEl = document.getElementById("login-error");
	errorEl.hidden = true;
	const email = document.getElementById("email").value.trim();
	const password = document.getElementById("password").value;
	const totpField = document.getElementById("totp_code");
	const totp = totpField ? totpField.value.trim() : "";

	const res = await api("/api/v1/auth/login", {
		method: "POST",
		body: JSON.stringify({ email, password, totp_code: totp }),
	});
	if (res.ok) {
		setSession(res.data.access_token, res.data.refresh_token);
		location.href = "/";
		return;
	}
	const msg = errorMessage(res.data) || "Sign in failed";
	if (res.status === 401 && res.data && res.data.error && res.data.error.code === "invalid_otp") {
		const field = document.getElementById("totp_code");
		if (field) { field.hidden = false; field.focus(); }
		errorEl.textContent = "Enter your two-factor code to finish signing in.";
	} else {
		errorEl.textContent = msg;
	}
	errorEl.hidden = false;
}

/* ---------------- 2FA setup ---------------- */

async function handleSetup(e) {
	e.preventDefault();
	const errorEl = document.getElementById("setup-error");
	errorEl.hidden = true;
	const email = document.getElementById("email").value.trim();
	const password = document.getElementById("password").value;

	const res = await api("/api/v1/auth/otp/setup", {
		method: "POST",
		body: JSON.stringify({ email, password }),
	});
	if (!res.ok) {
		errorEl.textContent = errorMessage(res.data) || "Two-factor setup failed";
		errorEl.hidden = false;
		return;
	}
	const setup = res.data;
	document.getElementById("qr-container").innerHTML =
		`<img id="qr" src="data:image/png;base64,${setup.otp_qr_code}" alt="TOTP QR code" width="256" height="256">`;
	document.getElementById("secret-value").textContent = setup.otp_secret;
	document.getElementById("otpauth-url").textContent = setup.otpauth_url;
	document.getElementById("setup-step").hidden = false;

	const codeInput = document.getElementById("setup-code");
	if (codeInput) { codeInput.hidden = false; codeInput.focus(); }
}

async function handleSetupConfirm(e) {
	e.preventDefault();
	const errorEl = document.getElementById("setup-error");
	errorEl.hidden = true;
	const email = document.getElementById("email").value.trim();
	const code = (document.getElementById("setup-code") || document.getElementById("totp_code") || {}).value || "";

	const res = await api("/api/v1/auth/otp/confirm", {
		method: "POST",
		body: JSON.stringify({ email, code }),
	});
	if (res.ok) {
		document.getElementById("setup-success").hidden = false;
	} else {
		errorEl.textContent = errorMessage(res.data) || "Two-factor confirmation failed";
		errorEl.hidden = false;
	}
}

/* ---------------- files ---------------- */

async function loadFolder(folderId) {
	currentFolderId = folderId;
	const foldersRes = await api("/api/v1/folders?parent_id=" + (folderId || ""));
	const filesRes = await api("/api/v1/files?folder_id=" + (folderId || "") + "&limit=100");

	renderFolders(foldersRes.data ? foldersRes.data.items : []);
	renderFiles(filesRes.data ? filesRes.data.items : []);
}

function renderFolders(items) {
	const el = document.getElementById("folder-list");
	el.innerHTML = "";
	if (!items.length) { el.innerHTML = '<p class="empty">No folders yet.</p>'; return; }
	for (const f of items) {
		const row = document.createElement("div");
		row.className = "list-row folder-row";
		row.dataset.id = f.id;
		row.innerHTML = `<span class="list-icon">📁</span><span class="list-name"></span><span class="list-meta"></span>`;
		row.querySelector(".list-name").textContent = f.name;
		row.querySelector(".list-meta").textContent = new Date(f.created_at).toLocaleDateString();
		row.addEventListener("click", () => loadFolder(f.id));
	 el.appendChild(row);
	}
}

function renderFiles(items) {
	const el = document.getElementById("file-list");
	el.innerHTML = "";
	if (!items.length) { el.innerHTML = '<p class="empty">No files yet.</p>'; return; }
	for (const f of items) {
		const row = document.createElement("div");
		row.className = "list-row file-row";
		row.dataset.id = f.id;
		row.innerHTML = `
			<span class="list-icon">📄</span>
			<span class="list-name" title="${escapeHtml(f.name)}">${escapeHtml(f.name)}</span>
			<span class="list-meta">${formatSize(f.size)}</span>
			<button class="btn btn-ghost btn-sm" type="button" data-action="download">Download</button>
			<button class="btn btn-ghost btn-sm" type="button" data-action="delete">Delete</button>`;
		row.querySelector('[data-action="download"]').addEventListener("click", () => downloadFile(f));
		row.querySelector('[data-action="delete"]').addEventListener("click", () => deleteFile(f));
		el.appendChild(row);
	}
}

async function createFolder(name) {
	const res = await api("/api/v1/folders", {
		method: "POST",
		body: JSON.stringify({ name, parent_id: currentFolderId }),
	});
	if (res.ok) { await loadFolder(currentFolderId); return true; }
	showStatus(errorMessage(res.data) || "Failed to create folder", true);
	return false;
}

async function uploadFiles(files) {
	for (const file of files) {
		const formData = new FormData();
		formData.append("file", file);
		const res = await api(`/api/v1/files?folder_id=${currentFolderId || ""}`, {
			method: "POST",
			body: formData,
		});
		if (!res.ok) { showStatus(`Upload failed: ${errorMessage(res.data)}`, true); return; }
	}
	await loadFolder(currentFolderId);
	showStatus("Upload complete");
}

async function deleteFile(f) {
	const res = await api(`/api/v1/files/${f.id}`, { method: "DELETE" });
	if (res.ok) { await loadFolder(currentFolderId); }
	else { showStatus(`Delete failed: ${errorMessage(res.data)}`, true); }
}

async function downloadFile(f) {
	const res = await api(`/api/v1/files/${f.id}/content`);
	if (!res.ok) { showStatus(`Download failed: ${errorMessage(res.data)}`, true); return; }
	const blob = await res.blob();
	const url = URL.createObjectURL(blob);
	const a = document.createElement("a");
	a.href = url;
	a.download = f.name;
	document.body.appendChild(a);
	a.click();
	a.remove();
	URL.revokeObjectURL(url);
}

/* ---------------- helpers ---------------- */

function escapeHtml(s) {
	return String(s).replace(/[&<>"']/g, (c) => ({
		"&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
	}[c]));
}

function formatSize(bytes) {
	if (bytes == null) { return ""; }
	if (bytes < 1024) { return `${bytes} B`; }
	const units = ["KB", "MB", "GB", "TB"];
	let v = bytes; let i = -1;
	do { v /= 1024; i++; } while (v >= 1024 && i < units.length - 1);
	return `${v.toFixed(v >= 100 ? 0 : 1)} ${units[i]}`;
}

/* ---------------- index page wiring ---------------- */

async function initIndex() {
	if (!getToken()) { location.href = "/login"; return; }
	document.getElementById("app").hidden = false;
	await loadFolder(null);
}

function bindIndex() {
	const fileInput = document.getElementById("file-input");
	const uploadBtn = document.getElementById("upload");
	const newFolderBtn = document.getElementById("new-folder");
	const signOutBtn = document.getElementById("sign-out");
	const dropZone = document.getElementById("drop-zone");
	const folderSection = document.getElementById("folder-section");
	const fileSection = document.getElementById("file-section");

	uploadBtn.addEventListener("click", () => fileInput.click());
	fileInput.addEventListener("change", async () => {
		if (fileInput.files && fileInput.files.length) { await uploadFiles([...fileInput.files]); fileInput.value = ""; }
	});
	newFolderBtn.addEventListener("click", () => {
		const toolbar = document.querySelector(".toolbar");
		if (toolbar.querySelector("form.new-folder-form")) { return; }
		const form = document.createElement("form");
		form.className = "new-folder-form";
		form.innerHTML = `<input class="input" placeholder="Folder name" required><button class="btn btn-primary" type="submit">Create</button><button class="btn btn-ghost" type="button">Cancel</button>`;
		form.addEventListener("submit", async (ev) => {
			ev.preventDefault();
			const input = form.querySelector("input");
			if (!input.value || !input.value.trim()) { return; }
			const ok = await createFolder(input.value.trim());
			if (ok) { form.remove(); }
		});
		toolbar.appendChild(form);
	});
	signOutBtn.addEventListener("click", async () => {
		const refresh = getRefreshToken();
		if (refresh) { try { await api("/api/v1/auth/logout", { method: "POST", body: JSON.stringify({ refresh_token: refresh }) }); } catch { /* ignore */ } }
		clearSession();
		location.href = "/login";
	});

	dropZone.addEventListener("dragover", (e) => { e.preventDefault(); dropZone.classList.add("drag-over"); });
	dropZone.addEventListener("dragleave", (e) => { if (e.relatedTarget === null) dropZone.classList.remove("drag-over"); });
	dropZone.addEventListener("drop", (e) => {
		e.preventDefault();
		dropZone.classList.remove("drag-over");
		if (e.dataTransfer && e.dataTransfer.files && e.dataTransfer.files.length) { uploadFiles([...e.dataTransfer.files]); }
	});

	// Row actions (download / delete) are bound at render time.
	document.addEventListener("click", async (e) => {
		const btn = e.target.closest("[data-action]");
		if (!btn || !app.contains(btn)) { return; }
		const row = btn.closest(".list-row");
		if (!row) { return; }
		const id = row.dataset.id;
		const name = row.querySelector(".list-name") ? row.querySelector(".list-name").textContent : "";
		if (btn.dataset.action === "download") { await downloadFile({ id, name }); }
		if (btn.dataset.action === "delete") {
			const res = await api(`/api/v1/files/${id}`, { method: "DELETE" });
			if (res.ok) { await loadFolder(currentFolderId); }
			else { showStatus(`Delete failed: ${errorMessage(res.data)}`, true); }
		}
	});
}

/* ---------------- bootstrap ---------------- */

document.addEventListener("DOMContentLoaded", async () => {
	const app = document.getElementById("app");
	if (app) {
		// Main page: guard client-side, redirect to /login without a token.
		bindIndex();
		await initIndex();
		return;
	}

	const loginForm = document.getElementById("login-form");
	if (loginForm) {
		loginForm.addEventListener("submit", handleLogin);
		return;
	}

	const setupForm = document.getElementById("setup-form");
	if (setupForm) {
		setupForm.addEventListener("submit", handleSetup);
		const confirmForm = document.getElementById("setup-confirm");
		if (confirmForm) { confirmForm.addEventListener("submit", handleSetupConfirm); }
		return;
	}
});
