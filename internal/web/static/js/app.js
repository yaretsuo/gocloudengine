// gocloudengine web UI: vanilla JS, talks to the JSON API with the Bearer
// access token kept in localStorage.

const session = CloudSession.create();
const THEME_KEY = "theme";

let currentFolderId = null; // null = root
let folderPath = []; // [{ id, name }] from root to the current folder
let statusTimer = null;
let activeMenuFile = null;
let activeMenuButton = null;
let lastFocusedBeforeModal = null;
let previewUrl = null;
let previewRequest = null;
let previewFile = null;
let previewTrigger = null;
let pdfDoc = null;
let pdfLoadingTask = null;
let pdfRenderTask = null;
let pdfRenderId = 0;
let pdfPageNumber = 1;
let pdfScale = 1;

function getToken() { const value = session.read(); return value ? value.access : null; }
let observedEpoch = session.read()?.epoch;
window.addEventListener("storage", (event) => {
	if (event.key !== "gce.session.epoch") { return; }
	const current = session.read();
	if (observedEpoch && current?.epoch !== observedEpoch) { location.href = "/login"; }
});

/* ---------------- theme & icons ---------------- */

function refreshIcons() {
	if (window.lucide && typeof window.lucide.createIcons === "function") {
		window.lucide.createIcons();
	}
}

function applyTheme(dark, persist) {
	document.documentElement.classList.toggle("dark", dark);
	if (persist) {
		try { localStorage.setItem(THEME_KEY, dark ? "dark" : "light"); } catch { /* ignore */ }
	}
	document.querySelectorAll("#theme-toggle").forEach((btn) => {
		btn.setAttribute("aria-pressed", dark ? "true" : "false");
		btn.setAttribute("title", dark ? "Switch to light theme" : "Switch to dark theme");
	});
}

function initTheme() {
	let stored = null;
	try { stored = localStorage.getItem(THEME_KEY); } catch { /* ignore */ }
	applyTheme(stored === "dark", false);

	const toggle = document.getElementById("theme-toggle");
	if (!toggle) { return; }
	toggle.addEventListener("click", () => {
		const dark = !document.documentElement.classList.contains("dark");
		applyTheme(dark, true);
	});
}

/* ---------------- mobile sidebar ---------------- */

function setSidebarOpen(open) {
	const sidebar = document.getElementById("sidebar");
	const backdrop = document.getElementById("sidebar-backdrop");
	if (sidebar) { sidebar.classList.toggle("is-open", open); }
	if (backdrop) { backdrop.classList.toggle("is-open", open); }
}

function closeSidebar() { setSidebarOpen(false); }

/* ---------------- authenticated requests ---------------- */

const PUBLIC_AUTH_PATHS = new Set(["/api/v1/auth/login", "/api/v1/auth/refresh", "/api/v1/auth/logout"]);
function redirectToLogin() {
	if (window.location.pathname !== "/login") { window.location.href = "/login"; }
}

async function fetchWithAuth(input, init = {}) {
	const request = new Request(input, init);
	const path = new URL(request.url, window.location.origin).pathname;
	const isPublicAuth = PUBLIC_AUTH_PATHS.has(path);
	const originalSession = session.read();

	if (!isPublicAuth) {
		const token = originalSession?.access;
		if (token) { request.headers.set("Authorization", `Bearer ${token}`); }
	}

	// Clone before fetch() consumes the body: a Request body can be read only
	// once, which is critical for multipart file uploads that need to be
	// replayed after a silent refresh.
	const retryRequest = request.clone();

	let response = await fetch(request);
	if (response.status !== 401 || isPublicAuth) { return response; }

	let token;
	try {
		const updated = await session.refresh(originalSession);
		if (session.read()?.epoch !== originalSession?.epoch) { return response; }
		token = updated.access;
	} catch {
		redirectToLogin();
		return response;
	}

	retryRequest.headers.set("Authorization", `Bearer ${token}`);
	// Retry at most once; any further 401 is returned to the caller.
	return fetch(retryRequest);
}

async function api(path, options = {}) {
	const headers = { ...(options.headers || {}) };
	if (options.body instanceof FormData) {
		// Let the browser set the multipart boundary.
	} else {
		headers["Content-Type"] = "application/json";
	}
	const res = await fetchWithAuth(path, { ...options, headers });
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
	if (statusTimer) { clearTimeout(statusTimer); }
	statusTimer = setTimeout(() => {
		el.hidden = true;
		statusTimer = null;
	}, isError ? 6000 : 3500);
}

/* ---------------- login ---------------- */

function setLoginButtonLabel(label) {
	const button = document.getElementById("login-submit");
	const text = button ? button.querySelector("span") : null;
	if (text) { text.textContent = label; }
}

function revealTOTPField() {
	const group = document.getElementById("totp-group");
	if (!group || !group.classList.contains("hidden")) {
		return;
	}
	group.classList.remove("hidden");
	if (typeof group.animate === "function") {
		group.animate(
			[
				{ opacity: 0, transform: "translateY(-6px)" },
				{ opacity: 1, transform: "translateY(0)" },
			],
			{ duration: 180, easing: "ease-out" },
		);
	}
	const field = document.getElementById("totp");
	if (field) { field.focus(); }
}

async function handleLogin(e) {
	e.preventDefault();
	const errorEl = document.getElementById("login-error");
	errorEl.hidden = true;
	const email = document.getElementById("email").value.trim();
	const password = document.getElementById("password").value;
	const totpField = document.getElementById("totp");
	const totp = totpField ? totpField.value.trim() : "";

	let res;
	try { res = await session.login({ email, password, totp_code: totp }); } catch {
		errorEl.textContent = "Sign in could not complete. Please try again."; errorEl.hidden = false; return;
	}
	if (res.ok) {
		location.href = "/";
		return;
	}

	const code = res.data && res.data.error ? res.data.error.code : "";
	const group = document.getElementById("totp-group");
	const totpVisible = group && !group.classList.contains("hidden");

	if (res.status === 401 && code === "invalid_otp") {
		if (!totpVisible) {
			revealTOTPField();
			setLoginButtonLabel("Verify code");
			errorEl.textContent = totp
				? "That code is not valid. Try the next one."
				: "Enter the 6-digit code from your authenticator app.";
			if (totp && totpField) { totpField.select(); }
		} else if (!totp) {
			errorEl.textContent = "Enter the 6-digit code from your authenticator app.";
			if (totpField) { totpField.focus(); }
		} else {
			errorEl.textContent = "That code is not valid. Try the next one.";
			if (totpField) { totpField.focus(); totpField.select(); }
		}
	} else {
		errorEl.textContent = errorMessage(res.data) || "Sign in failed";
	}
	errorEl.hidden = false;
}

/* ---------------- 2FA setup ---------------- */

async function loadSetupProfile() {
	const res = await api("/api/v1/me");
	if (!res.ok || !res.data) { return; }
	const account = document.getElementById("setup-account");
	if (account) { account.textContent = res.data.email || ""; }
}

async function handleSetup(e) {
	e.preventDefault();
	const errorEl = document.getElementById("setup-error");
	errorEl.hidden = true;
	const password = document.getElementById("password").value;

	const res = await api("/api/v1/auth/otp/setup", {
		method: "POST",
		body: JSON.stringify({ password, totp_code: document.getElementById("current-totp").value.trim() }),
	});
	if (!res.ok) {
		errorEl.textContent = errorMessage(res.data) || "Two-factor setup failed";
		errorEl.hidden = false;
		return;
	}
	const setup = res.data;
	if (!setup || !setup.otp_qr_code) {
		errorEl.textContent = "Two-factor setup returned an invalid response";
		errorEl.hidden = false;
		return;
	}
	document.getElementById("qr-container").innerHTML =
		`<img id="qr" src="data:image/png;base64,${setup.otp_qr_code}" alt="TOTP QR code" width="256" height="256">`;
	document.getElementById("secret-value").textContent = setup.otp_secret;
	document.getElementById("otpauth-url").textContent = setup.otpauth_url;

	const setupForm = document.getElementById("setup-form");
	if (setupForm) { setupForm.hidden = true; }
	const step = document.getElementById("setup-step");
	if (step) {
		step.hidden = false;
		step.scrollIntoView({ behavior: "smooth", block: "center" });
	}

	const codeInput = document.getElementById("setup-code");
	if (codeInput) { codeInput.focus(); }
}

async function handleSetupConfirm(e) {
	e.preventDefault();
	const errorEl = document.getElementById("setup-confirm-error");
	errorEl.hidden = true;
	const code = (document.getElementById("setup-code") || {}).value || "";

	const res = await api("/api/v1/auth/otp/confirm", {
		method: "POST",
		body: JSON.stringify({ code }),
	});
	if (res.ok) {
		await session.logout();
		document.getElementById("setup-confirm").hidden = true;
		document.getElementById("setup-success").hidden = false;
	} else {
		errorEl.textContent = errorMessage(res.data) || "Two-factor confirmation failed";
		errorEl.hidden = false;
	}
}

/* ---------------- files ---------------- */

let folderLoadGeneration = 0;
let folderPagination = null;
let visibleFolderCount = 0;
function folderListURL(folderId, cursor) {
	const query = new URLSearchParams({ parent_id: folderId || "", limit: "200" });
	if (cursor) { query.set("cursor", cursor); }
	return "/api/v1/folders?" + query;
}

function updateFolderMore() {
	const button = document.getElementById("folder-more");
	if (button) {
		button.hidden = !folderPagination?.cursor;
		button.disabled = !!folderPagination?.loading;
	}
}

async function loadFolder(folderId) {
	currentFolderId = folderId;
	const generation = ++folderLoadGeneration;
	folderPagination = { folderId, generation, cursor: null, loading: false };
	updateFolderMore();
	renderBreadcrumbs();
	try {
		const [foldersRes, filesRes] = await Promise.all([
			api(folderListURL(folderId)),
			api("/api/v1/files?folder_id=" + (folderId || "") + "&limit=100"),
		]);
		if (generation !== folderLoadGeneration) { return; }
		const folders = Array.isArray(foldersRes.data?.items) ? foldersRes.data.items : [];
		if (!foldersRes.ok) { showStatus(errorMessage(foldersRes.data), true); }
		folderPagination.cursor = foldersRes.ok ? foldersRes.data?.next_cursor : null;
		renderFolders(folders);
		renderFiles(Array.isArray(filesRes.data?.items) ? filesRes.data.items : []);
		updateFolderMore();
	} catch {
		if (generation === folderLoadGeneration) {
			showStatus("Could not load this folder. Please try again.", true);
		}
	}
}

async function loadMoreFolders() {
	const page = folderPagination;
	if (!page?.cursor || page.loading) { return; }
	page.loading = true;
	updateFolderMore();
	try {
		const res = await api(folderListURL(page.folderId, page.cursor));
		if (page.generation !== folderLoadGeneration) { return; }
		if (!res.ok || !Array.isArray(res.data?.items)) {
			showStatus(errorMessage(res.data), true);
			return;
		}
		renderFolders(res.data.items, true);
		page.cursor = res.data.next_cursor;
	} catch {
		if (page.generation === folderLoadGeneration) {
			showStatus("Could not load more folders. Please try again.", true);
		}
	} finally {
		page.loading = false;
		if (page.generation === folderLoadGeneration) { updateFolderMore(); }
	}
}

function openFolder(folder) {
	folderPath.push({ id: folder.id, name: folder.name });
	closeSidebar();
	loadFolder(folder.id);
}

function goToCrumb(index) {
	if (index === 0) {
		folderPath = [];
		loadFolder(null);
		return;
	}
	folderPath = folderPath.slice(0, index);
	loadFolder(folderPath[index - 1].id);
}

function renderBreadcrumbs() {
	const nav = document.getElementById("breadcrumbs");
	if (!nav) { return; }

	const parts = [{ id: null, name: "My files" }, ...folderPath];
	nav.innerHTML = "";
	parts.forEach((part, index) => {
		if (index > 0) {
			const sep = document.createElement("span");
			sep.className = "crumb-sep";
			sep.innerHTML = '<i data-lucide="chevron-right"></i>';
			nav.appendChild(sep);
		}

		const btn = document.createElement("button");
		btn.type = "button";
		btn.className = "crumb" + (index === parts.length - 1 ? " crumb-current" : "");
		if (index === 0) {
			btn.innerHTML = '<i data-lucide="home"></i>';
			const label = document.createElement("span");
			label.textContent = part.name;
			btn.appendChild(label);
		} else {
			btn.textContent = part.name;
		}
		if (index !== parts.length - 1) {
			btn.addEventListener("click", () => goToCrumb(index));
		}
		nav.appendChild(btn);
	});
	refreshIcons();
}

function emptyState(icon, title, text, uploadAction) {
	const iconMarkup = uploadAction
		? `<label for="file-input" class="empty-icon empty-icon-action" aria-label="Choose files to upload"><i data-lucide="${icon}"></i></label>`
		: `<div class="empty-icon"><i data-lucide="${icon}"></i></div>`;
	return `<div class="empty-state">
		${iconMarkup}
		<p class="empty-title">${title}</p>
		<p class="empty-text">${text}</p>
	</div>`;
}

function setCount(id, count) {
	const el = document.getElementById(id);
	if (el) { el.textContent = String(count); }
}

function renderFolders(items, append = false) {
	const el = document.getElementById("folder-list");
	if (!el) { return; }
	if (!append) { el.innerHTML = ""; visibleFolderCount = 0; }
	visibleFolderCount += items.length;
	setCount("folder-count", visibleFolderCount);

	if (!items.length && !append) {
		el.innerHTML = emptyState("folder-plus", "No folders yet", "Create a folder to keep your files organized.");
		refreshIcons();
		return;
	}

	for (const f of items) {
		const card = document.createElement("div");
		card.className = "file-card folder-card folder-row";
		card.dataset.id = f.id;
		card.setAttribute("role", "button");
		card.tabIndex = 0;
		card.innerHTML = `
			<div class="file-card-top">
				<span class="file-icon icon-folder"><i data-lucide="folder"></i></span>
			</div>
			<div class="file-card-body">
				<p class="file-name"></p>
				<p class="file-meta"><span>Folder</span><span class="dot file-date-dot"></span><span class="file-date">${formatDate(f.created_at)}</span></p>
			</div>`;
		const name = card.querySelector(".file-name");
		name.textContent = f.name;
		name.title = f.name;
		card.addEventListener("click", () => openFolder(f));
		card.addEventListener("keydown", (e) => {
			if (e.key === "Enter" || e.key === " ") {
				e.preventDefault();
				openFolder(f);
			}
		});
		el.appendChild(card);
	}
	refreshIcons();
}

function renderFiles(items) {
	const el = document.getElementById("file-list");
	if (!el) { return; }
	el.innerHTML = "";
	setCount("file-count", items.length);

	if (!items.length) {
		el.innerHTML = emptyState("file-up", "No files yet", "Click the icon, use the Upload button, or drop files anywhere on this page.", true);
		refreshIcons();
		return;
	}

	for (const f of items) {
		const visual = fileVisual(f);
		const card = document.createElement("div");
		card.className = "file-card file-row";
		card.dataset.id = f.id;
		card.innerHTML = `
			<div class="file-card-top">
				<span class="file-icon ${visual.cls}"><i data-lucide="${visual.icon}"></i></span>
				<div class="file-card-actions">
					<button class="icon-btn" type="button" data-action="menu" title="More actions" aria-label="More actions" aria-haspopup="menu" aria-expanded="false">
						<i data-lucide="more-vertical"></i>
					</button>
				</div>
			</div>
			<div class="file-card-body">
				<p class="file-name"></p>
				<p class="file-meta">
					<span>${visual.label}</span><span class="dot"></span><span>${formatSize(f.size)}</span><span class="dot file-date-dot"></span><span class="file-date">${formatDate(f.created_at)}</span>
				</p>
			</div>`;
		const name = card.querySelector(".file-name");
		name.textContent = f.name;
		name.title = f.name;

		const menuButton = card.querySelector('[data-action="menu"]');
		menuButton.addEventListener("click", (e) => {
			e.stopPropagation();
			openFileMenu(menuButton, f);
		});

		if (isPreviewable(f)) {
			card.classList.add("file-card-preview");
			card.tabIndex = 0;
			card.setAttribute("role", "button");
			card.setAttribute("aria-label", `Preview ${f.name}`);
			card.addEventListener("click", (e) => {
				if (e.target.closest('[data-action="menu"]')) { return; }
				openPreview(f, card);
			});
			card.addEventListener("keydown", (e) => {
				if (e.target !== card) { return; }
				if (e.key === "Enter" || e.key === " ") {
					e.preventDefault();
					openPreview(f, card);
				}
			});
		}
		el.appendChild(card);
	}
	refreshIcons();
}

function fileVisual(f) {
	const name = String(f.name || "").toLowerCase();
	const mime = String(f.mime || "").toLowerCase();
	const ext = name.includes(".") ? name.split(".").pop() : "";

	if (mime === "application/pdf" || ext === "pdf") {
		return { icon: "file-text", cls: "icon-pdf", label: "PDF" };
	}
	if (mime.startsWith("image/")) {
		return { icon: "image", cls: "icon-image", label: "Image" };
	}
	if (mime.startsWith("video/")) {
		return { icon: "video", cls: "icon-video", label: "Video" };
	}
	if (mime.startsWith("audio/")) {
		return { icon: "music", cls: "icon-audio", label: "Audio" };
	}
	if (/zip|rar|7z|tar|gzip/.test(mime) || ["zip", "rar", "7z", "tar", "gz"].includes(ext)) {
		return { icon: "archive", cls: "icon-archive", label: "Archive" };
	}
	if (mime.startsWith("text/") || ["txt", "md", "csv", "json", "log"].includes(ext)) {
		return { icon: "file-text", cls: "icon-text", label: "Document" };
	}
	return { icon: "file", cls: "icon-generic", label: "File" };
}

/* ---------------- preview ---------------- */

function isPreviewable(file) {
	const mime = String((file && file.mime) || "").toLowerCase();
	return mime.startsWith("image/") || mime === "application/pdf";
}

async function getPDFJS() {
	let lib;
	try {
		lib = await import("/static/vendor/pdfjs/pdf.min.mjs");
	} catch {
		throw new Error("PDF viewer is not available. Reload the page and try again.");
	}
	lib.GlobalWorkerOptions.workerSrc = "/static/vendor/pdfjs/pdf.worker.min.mjs";
	return lib;
}

function showPreviewError(message) {
	const spinner = document.getElementById("preview-spinner");
	const errorEl = document.getElementById("preview-error");
	const img = document.getElementById("preview-image");
	const pdfWrap = document.getElementById("preview-pdf-wrap");
	if (spinner) { spinner.hidden = true; }
	if (img) { img.hidden = true; }
	if (pdfWrap) { pdfWrap.hidden = true; }
	if (errorEl) {
		errorEl.textContent = message || "Could not load this preview.";
		errorEl.hidden = false;
	}
}

function destroyPDFTask(task) {
	// PDF.js 6 owns the document/worker through its loading task, even after
	// task.promise resolves. PDFDocumentProxy no longer has destroy().
	if (task && !task.destroyed) { void task.destroy().catch(() => { /* already closing */ }); }
}

function clearPDFViewer() {
	if (pdfRenderTask) {
		try { pdfRenderTask.cancel(); } catch { /* already finished */ }
		pdfRenderTask = null;
	}
	if (pdfLoadingTask) {
		destroyPDFTask(pdfLoadingTask);
		pdfLoadingTask = null;
	}
	pdfDoc = null;
	pdfRenderId++;
	pdfPageNumber = 1;
	pdfScale = 1;

	const canvas = document.getElementById("pdf-canvas");
	if (canvas) {
		const ctx = canvas.getContext("2d");
		if (ctx) {
			ctx.setTransform(1, 0, 0, 1, 0, 0);
			ctx.clearRect(0, 0, canvas.width, canvas.height);
		}
		canvas.width = 0;
		canvas.height = 0;
		canvas.style.width = "";
		canvas.style.height = "";
	}

	const wrap = document.getElementById("preview-pdf-wrap");
	if (wrap) { wrap.hidden = true; }
}

function closePreview() {
	if (previewRequest) {
		previewRequest.abort();
		previewRequest = null;
	}

	const modal = document.getElementById("preview-modal");
	if (!modal) { return; }

	modal.hidden = true;
	document.body.classList.remove("modal-open");

	const img = document.getElementById("preview-image");
	if (img) {
		img.hidden = true;
		img.removeAttribute("src");
		img.alt = "";
		img.onerror = null;
	}

	clearPDFViewer();

	if (previewUrl) {
		URL.revokeObjectURL(previewUrl);
		previewUrl = null;
	}

	const spinner = document.getElementById("preview-spinner");
	if (spinner) { spinner.hidden = true; }
	const errorEl = document.getElementById("preview-error");
	if (errorEl) { errorEl.hidden = true; errorEl.textContent = ""; }
	const fileName = document.getElementById("preview-file-name");
	if (fileName) { fileName.textContent = ""; }

	if (previewTrigger && typeof previewTrigger.focus === "function") {
		previewTrigger.focus({ preventScroll: true });
	}
	previewTrigger = null;
	previewFile = null;
}

function fitPDFScale(page) {
	const scroll = document.getElementById("pdf-scroll");
	const width = scroll ? Math.max(0, scroll.clientWidth - 32) : 0;
	const base = page.getViewport({ scale: 1 });
	if (!width || !base.width) { return 1; }
	return Math.min(3, Math.max(0.5, width / base.width));
}

async function renderPDFPage(pageNumber) {
	const doc = pdfDoc;
	if (!doc) { return; }
	const renderId = ++pdfRenderId;

	if (pdfRenderTask) {
		try { pdfRenderTask.cancel(); } catch { /* already finished */ }
		pdfRenderTask = null;
	}

	const page = await doc.getPage(pageNumber);
	if (!pdfDoc || pdfDoc !== doc || renderId !== pdfRenderId) { return; }

	const viewport = page.getViewport({ scale: pdfScale });
	const canvas = document.getElementById("pdf-canvas");
	if (!canvas) { return; }
	const ctx = canvas.getContext("2d");
	if (!ctx) { throw new Error("Canvas is not supported in this browser."); }

	const outputScale = Math.min(window.devicePixelRatio || 1, 2);
	canvas.width = Math.floor(viewport.width * outputScale);
	canvas.height = Math.floor(viewport.height * outputScale);
	canvas.style.width = `${Math.floor(viewport.width)}px`;
	canvas.style.height = `${Math.floor(viewport.height)}px`;

	ctx.setTransform(1, 0, 0, 1, 0, 0);
	ctx.clearRect(0, 0, canvas.width, canvas.height);
	const task = page.render({
		canvas,
		viewport,
		transform: [outputScale, 0, 0, outputScale, 0, 0],
	});
	pdfRenderTask = task;
	try {
		await task.promise;
	} catch (err) {
		if (!err || err.name !== "RenderingCancelledException") { throw err; }
	} finally {
		if (pdfRenderTask === task) { pdfRenderTask = null; }
	}
}

function updatePDFControls() {
	const pageInfo = document.getElementById("pdf-page-info");
	const zoomInfo = document.getElementById("pdf-zoom-info");
	const prev = document.getElementById("pdf-prev");
	const next = document.getElementById("pdf-next");
	const total = pdfDoc ? pdfDoc.numPages : 0;
	if (pageInfo) {
		pageInfo.textContent = `Страница ${pdfDoc ? pdfPageNumber : 0} из ${total}`;
	}
	if (zoomInfo) { zoomInfo.textContent = `${Math.round(pdfScale * 100)}%`; }
	if (prev) { prev.disabled = !pdfDoc || pdfPageNumber <= 1; }
	if (next) { next.disabled = !pdfDoc || pdfPageNumber >= total; }
}

async function loadPDF(blob, controller) {
	const pdfjs = await getPDFJS();
	if (controller.signal.aborted) { return; }
	const data = await blob.arrayBuffer();
	if (controller.signal.aborted) { return; }

	const wrap = document.getElementById("preview-pdf-wrap");
	// Unhide before measuring: the scroll container has no width while hidden.
	if (wrap) { wrap.hidden = false; }

	const loadingTask = pdfjs.getDocument({
		data: new Uint8Array(data),
		// Defense in depth; the shipped version fixes CVE-2024-4367 itself.
		isEvalSupported: false,
		// Keep script-src 'self' without unsafe-eval/wasm-unsafe-eval.
		// Upstream JS fallbacks handle JPEG2000/JBIG2; ICC uses its fallback.
		useWasm: false,
		cMapUrl: "/static/vendor/pdfjs/cmaps/",
		cMapPacked: true,
		standardFontDataUrl: "/static/vendor/pdfjs/standard_fonts/",
		wasmUrl: "/static/vendor/pdfjs/wasm/",
	});
	pdfLoadingTask = loadingTask;
	let doc;
	try {
		doc = await loadingTask.promise;
	} catch (err) {
		if (pdfLoadingTask === loadingTask) { pdfLoadingTask = null; }
		destroyPDFTask(loadingTask);
		throw err;
	}

	if (controller.signal.aborted) {
		if (pdfLoadingTask === loadingTask) { pdfLoadingTask = null; }
		destroyPDFTask(loadingTask);
		return;
	}

	pdfDoc = doc;
	pdfPageNumber = 1;
	const firstPage = await doc.getPage(1);
	if (controller.signal.aborted) { return; }
	pdfScale = fitPDFScale(firstPage);
	await renderPDFPage(1);
	if (controller.signal.aborted) { return; }
	updatePDFControls();

	const spinner = document.getElementById("preview-spinner");
	if (spinner) { spinner.hidden = true; }
}

async function goToPDFPage(delta) {
	if (!pdfDoc) { return; }
	const next = Math.min(Math.max(1, pdfPageNumber + delta), pdfDoc.numPages);
	if (next === pdfPageNumber) { return; }
	pdfPageNumber = next;
	updatePDFControls();
	try {
		await renderPDFPage(pdfPageNumber);
	} catch (err) {
		if (pdfDoc && err && err.name !== "RenderingCancelledException") {
			showPreviewError(errorMessage(err) || "Could not render this PDF page.");
		}
	}
	updatePDFControls();
}

async function changePDFZoom(factor) {
	if (!pdfDoc) { return; }
	const next = Math.min(4, Math.max(0.25, pdfScale * factor));
	if (next === pdfScale) { return; }
	pdfScale = next;
	updatePDFControls();
	try {
		await renderPDFPage(pdfPageNumber);
	} catch (err) {
		if (pdfDoc && err && err.name !== "RenderingCancelledException") {
			showPreviewError(errorMessage(err) || "Could not render this PDF page.");
		}
	}
	updatePDFControls();
}

async function openPreview(file, trigger) {
	if (!isPreviewable(file)) { return; }

	closePreview();

	const modal = document.getElementById("preview-modal");
	if (!modal) { return; }

	const mime = String(file.mime || "").toLowerCase();
	const isPDF = mime === "application/pdf";
	previewFile = file;
	previewTrigger = trigger || null;
	modal.hidden = false;
	document.body.classList.add("modal-open");

	const nameEl = document.getElementById("preview-file-name");
	if (nameEl) { nameEl.textContent = file.name; }
	const img = document.getElementById("preview-image");
	const spinner = document.getElementById("preview-spinner");
	const errorEl = document.getElementById("preview-error");
	if (img) { img.hidden = true; img.removeAttribute("src"); img.alt = ""; }
	if (spinner) { spinner.hidden = false; }
	if (errorEl) { errorEl.hidden = true; errorEl.textContent = ""; }
	if (img) {
		img.onerror = () => {
			img.hidden = true;
			showPreviewError("This image could not be displayed.");
		};
	}
	updatePDFControls();
	refreshIcons();

	const closeBtn = document.getElementById("preview-close");
	if (closeBtn) { closeBtn.focus({ preventScroll: true }); }

	const controller = new AbortController();
	previewRequest = controller;

	try {
		const res = await fetchWithAuth(`/api/v1/files/${encodeURIComponent(file.id)}/content`, {
			signal: controller.signal,
		});
		if (!res.ok) {
			let data = null;
			try { data = await res.json(); } catch { /* non-JSON error body */ }
			if (controller.signal.aborted) { return; }
			showPreviewError(errorMessage(data) || `Preview failed (${res.status})`);
			return;
		}

		const blob = await res.blob();
		if (controller.signal.aborted) { return; }

		if (isPDF) {
			await loadPDF(blob, controller);
		} else if (img) {
			previewUrl = URL.createObjectURL(blob);
			img.alt = file.name;
			img.src = previewUrl;
			img.hidden = false;
		}
	} catch (err) {
		if (controller.signal.aborted) { return; }
		if (err && err.name === "AbortError") { return; }
		showPreviewError(errorMessage(err) || "Could not load this preview.");
	} finally {
		if (previewRequest === controller) {
			previewRequest = null;
			if (!isPDF) {
				const activeSpinner = document.getElementById("preview-spinner");
				if (activeSpinner) { activeSpinner.hidden = true; }
			}
		}
	}
}

function bindPreview() {
	const modal = document.getElementById("preview-modal");
	if (!modal) { return; }

	const closeBtn = document.getElementById("preview-close");
	if (closeBtn) { closeBtn.addEventListener("click", closePreview); }

	const downloadBtn = document.getElementById("preview-download");
	if (downloadBtn) {
		downloadBtn.addEventListener("click", () => {
			if (previewFile) { downloadFile(previewFile); }
		});
	}

	const pdfDownload = document.getElementById("pdf-download");
	if (pdfDownload) {
		pdfDownload.addEventListener("click", () => {
			if (previewFile) { downloadFile(previewFile); }
		});
	}

	const prev = document.getElementById("pdf-prev");
	if (prev) { prev.addEventListener("click", () => { void goToPDFPage(-1); }); }
	const next = document.getElementById("pdf-next");
	if (next) { next.addEventListener("click", () => { void goToPDFPage(1); }); }
	const zoomOut = document.getElementById("pdf-zoom-out");
	if (zoomOut) { zoomOut.addEventListener("click", () => { void changePDFZoom(1 / 1.2); }); }
	const zoomIn = document.getElementById("pdf-zoom-in");
	if (zoomIn) { zoomIn.addEventListener("click", () => { void changePDFZoom(1.2); }); }

	modal.addEventListener("click", (e) => {
		if (e.target === modal) { closePreview(); }
	});

	document.addEventListener("keydown", (e) => {
		if (e.key === "Escape" && !modal.hidden) {
			e.preventDefault();
			closePreview();
		}
	});
}

async function loadProfile() {
	const res = await api("/api/v1/me");
	if (!res.ok || !res.data) { return; }

	const email = res.data.email || "";
	const used = Number(res.data.used_bytes) || 0;
	const quota = Number(res.data.quota_bytes) || 0;

	const emailEl = document.getElementById("profile-email");
	if (emailEl) { emailEl.textContent = email || "Account"; }

	const initialEl = document.getElementById("profile-initial");
	if (initialEl) {
		initialEl.textContent = (email.trim().charAt(0) || "U").toUpperCase();
		initialEl.title = email;
	}

	const storageText = document.getElementById("storage-text");
	if (storageText) { storageText.textContent = quota > 0 ? `${formatSize(used)} / ${formatSize(quota)}` : formatSize(used); }

	const detail = document.getElementById("storage-detail");
	if (detail) {
		detail.textContent = quota > 0
			? `${formatSize(used)} used of ${formatSize(quota)}`
			: `${formatSize(used)} used`;
	}

	const pct = quota > 0 ? Math.min(100, Math.max(0, (used / quota) * 100)) : 0;
	const fill = document.getElementById("storage-fill");
	if (fill) {
		fill.style.width = `${pct.toFixed(1)}%`;
		fill.classList.toggle("is-warn", pct >= 80 && pct < 95);
		fill.classList.toggle("is-danger", pct >= 95);
	}
	const bar = fill ? fill.parentElement : null;
	if (bar && bar.hasAttribute("role")) {
		bar.setAttribute("aria-valuenow", String(Math.round(pct)));
	}
}

/* ---------------- file menu & sharing ---------------- */

function openFileMenu(button, file) {
	const menu = document.getElementById("file-menu");
	if (!menu) { return; }
	if (activeMenuButton === button && !menu.hidden) {
		closeFileMenu();
		return;
	}
	closeFileMenu();

	activeMenuFile = file;
	activeMenuButton = button;
	button.setAttribute("aria-expanded", "true");

	menu.hidden = false;
	const rect = button.getBoundingClientRect();
	const menuRect = menu.getBoundingClientRect();

	let left = rect.right - menuRect.width;
	let top = rect.bottom + 6;
	if (left < 8) { left = 8; }
	if (left + menuRect.width > window.innerWidth - 8) {
		left = window.innerWidth - menuRect.width - 8;
	}
	if (top + menuRect.height > window.innerHeight - 8) {
		top = rect.top - menuRect.height - 6;
	}
	if (top < 8) { top = 8; }

	menu.style.left = `${left}px`;
	menu.style.top = `${top}px`;
	refreshIcons();

	const firstItem = menu.querySelector(".context-menu-item");
	// preventScroll keeps the page from jumping when the fixed-position menu
	// is focused; a scroll would otherwise trigger closeFileMenu().
	if (firstItem) { firstItem.focus({ preventScroll: true }); }
}

function closeFileMenu() {
	const menu = document.getElementById("file-menu");
	if (menu) { menu.hidden = true; }
	if (activeMenuButton) {
		activeMenuButton.setAttribute("aria-expanded", "false");
		activeMenuButton = null;
	}
	activeMenuFile = null;
}

async function shareFile(file, trigger) {
	showStatus("Creating share link…");
	const res = await api(`/api/v1/files/${file.id}/shares`, {
		method: "POST",
		body: JSON.stringify({}),
	});
	if (!res.ok) {
		showStatus(`Share failed: ${errorMessage(res.data)}`, true);
		return;
	}

	const data = res.data || {};
	const url = data.url || (data.token ? `${location.origin}/s/${data.token}` : "");
	if (!url) {
		showStatus("Share failed: empty link", true);
		return;
	}
	openShareModal(file, url, data.expires_at, trigger);
}

function openShareModal(file, url, expiresAt, trigger) {
	const modal = document.getElementById("share-modal");
	if (!modal) { return; }

	lastFocusedBeforeModal = trigger || document.activeElement;

	const nameEl = document.getElementById("share-file-name");
	if (nameEl) { nameEl.textContent = file.name; }

	const input = document.getElementById("share-link");
	if (input) { input.value = url; }

	const expiresEl = document.getElementById("share-expires");
	if (expiresEl) {
		const date = expiresAt ? new Date(expiresAt) : null;
		expiresEl.textContent = date && !Number.isNaN(date.getTime())
			? `Ссылка действует до ${date.toLocaleString()}`
			: "";
	}

	const copyBtn = document.getElementById("share-copy");
	if (copyBtn) {
		copyBtn.classList.remove("is-copied");
		const label = copyBtn.querySelector("span");
		if (label) { label.textContent = "Скопировать"; }
	}

	modal.hidden = false;
	document.body.classList.add("modal-open");
	refreshIcons();

	if (input) {
		setTimeout(() => { input.focus(); input.select(); }, 0);
	}
}

function closeShareModal() {
	const modal = document.getElementById("share-modal");
	if (!modal || modal.hidden) { return; }
	modal.hidden = true;
	document.body.classList.remove("modal-open");

	if (lastFocusedBeforeModal && typeof lastFocusedBeforeModal.focus === "function") {
		lastFocusedBeforeModal.focus();
	}
	lastFocusedBeforeModal = null;
}

async function copyShareLink() {
	const input = document.getElementById("share-link");
	const button = document.getElementById("share-copy");
	if (!input) { return; }

	let copied = false;
	try {
		if (navigator.clipboard && window.isSecureContext) {
			await navigator.clipboard.writeText(input.value);
			copied = true;
		}
	} catch {
		// Clipboard API may be blocked (permissions, headless browser, etc.).
		// Fall back to the legacy selection-based copy below.
	}

	if (!copied) {
		try {
			input.focus();
			input.select();
			copied = document.execCommand("copy");
		} catch {
			copied = false;
		}
	}

	if (!copied) {
		showStatus("Не удалось скопировать ссылку", true);
		return;
	}

	if (button) {
		const label = button.querySelector("span");
		button.classList.add("is-copied");
		if (label) { label.textContent = "Скопировано"; }
		setTimeout(() => {
			button.classList.remove("is-copied");
			if (label) { label.textContent = "Скопировать"; }
		}, 1800);
	}
}

function bindFileMenu() {
	const menu = document.getElementById("file-menu");
	const modal = document.getElementById("share-modal");
	if (!menu) { return; }

	menu.addEventListener("click", async (e) => {
		const item = e.target.closest("[data-menu-action]");
		if (!item) { return; }
		const file = activeMenuFile;
		const trigger = activeMenuButton;
		const action = item.dataset.menuAction;
		closeFileMenu();
		if (!file) { return; }

		if (action === "download") { await downloadFile(file); }
		if (action === "delete") { await deleteFile(file); }
		if (action === "share") { await shareFile(file, trigger); }
	});

	menu.addEventListener("keydown", (e) => {
		const items = [...menu.querySelectorAll(".context-menu-item")];
		if (!items.length) { return; }
		const index = items.indexOf(document.activeElement);
		if (e.key === "ArrowDown") {
			e.preventDefault();
			items[(index + 1) % items.length].focus();
		}
		if (e.key === "ArrowUp") {
			e.preventDefault();
			items[(index - 1 + items.length) % items.length].focus();
		}
		if (e.key === "Escape") {
			e.preventDefault();
			closeFileMenu();
		}
	});

	document.addEventListener("click", (e) => {
		if (!e.target.closest("#file-menu") && !e.target.closest('[data-action="menu"]')) {
			closeFileMenu();
		}
	});
	window.addEventListener("resize", closeFileMenu);
	window.addEventListener("scroll", closeFileMenu, true);

	if (modal) {
		modal.addEventListener("click", (e) => {
			if (e.target === modal) { closeShareModal(); }
		});
		const closeBtn = document.getElementById("share-close");
		const doneBtn = document.getElementById("share-done");
		const copyBtn = document.getElementById("share-copy");
		if (closeBtn) { closeBtn.addEventListener("click", closeShareModal); }
		if (doneBtn) { doneBtn.addEventListener("click", closeShareModal); }
		if (copyBtn) { copyBtn.addEventListener("click", copyShareLink); }
	}

	document.addEventListener("keydown", (e) => {
		if (e.key === "Escape") {
			closeFileMenu();
			closeShareModal();
		}
	});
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
	await loadProfile();
	showStatus("Upload complete");
}

async function deleteFile(f) {
	const res = await api(`/api/v1/files/${f.id}`, { method: "DELETE" });
	if (res.ok) {
		await loadFolder(currentFolderId);
		await loadProfile();
	} else {
		showStatus(`Delete failed: ${errorMessage(res.data)}`, true);
	}
}

async function downloadFile(f) {
	const res = await fetchWithAuth(`/api/v1/files/${f.id}/content`);
	if (!res.ok) {
		let data = null;
		try { data = await res.json(); } catch { /* non-JSON body */ }
		showStatus(`Download failed: ${errorMessage(data)}`, true);
		return;
	}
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

function formatSize(bytes) {
	if (bytes == null) { return ""; }
	if (bytes < 1024) { return `${bytes} B`; }
	const units = ["KB", "MB", "GB", "TB"];
	let v = bytes; let i = -1;
	do { v /= 1024; i++; } while (v >= 1024 && i < units.length - 1);
	return `${v.toFixed(v >= 100 ? 0 : 1)} ${units[i]}`;
}

function formatDate(value) {
	if (!value) { return ""; }
	const date = new Date(value);
	if (Number.isNaN(date.getTime())) { return ""; }
	return date.toLocaleDateString(undefined, { day: "numeric", month: "short", year: "numeric" });
}

/* ---------------- index page wiring ---------------- */

async function initIndex() {
	if (!getToken()) { location.href = "/login"; return; }
	document.getElementById("app").hidden = false;
	await Promise.all([loadFolder(null), loadProfile()]);
}

function bindIndex() {
	document.getElementById("folder-more")?.addEventListener("click", loadMoreFolders);
	const fileInput = document.getElementById("file-input");
	const uploadBtn = document.getElementById("upload");
	const newFolderBtn = document.getElementById("new-folder");
	const newFolderForm = document.getElementById("new-folder-form");
	const newFolderName = document.getElementById("new-folder-name");
	const newFolderCancel = document.getElementById("new-folder-cancel");
	const signOutBtn = document.getElementById("sign-out");
	const dropZone = document.getElementById("drop-zone");
	const sidebarToggle = document.getElementById("sidebar-toggle");
	const sidebarClose = document.getElementById("sidebar-close");
	const sidebarBackdrop = document.getElementById("sidebar-backdrop");

	// Upload (the sidebar label and the empty-state icon) opens the picker
	// natively through <label for="file-input">, so no programmatic .click()
	// is needed. Only the mobile sidebar needs closing here.
	if (uploadBtn) { uploadBtn.addEventListener("click", closeSidebar); }
	if (fileInput) {
		fileInput.addEventListener("change", async () => {
			const files = fileInput.files ? Array.from(fileInput.files) : [];
			// Reset the field immediately so selecting the same file again
			// still fires a `change` event.
			fileInput.value = "";
			if (!files.length) { return; }
			try {
				await uploadFiles(files);
			} catch (err) {
				showStatus(`Upload failed: ${errorMessage(err)}`, true);
			}
		});
	}

	if (newFolderBtn && newFolderForm && newFolderName) {
		newFolderBtn.addEventListener("click", () => {
			closeSidebar();
			newFolderForm.hidden = false;
			newFolderName.focus();
			refreshIcons();
		});
		newFolderForm.addEventListener("submit", async (ev) => {
			ev.preventDefault();
			const name = newFolderName.value.trim();
			if (!name) { return; }
			const ok = await createFolder(name);
			if (ok) {
				newFolderForm.reset();
				newFolderForm.hidden = true;
				showStatus("Folder created");
			}
		});
		if (newFolderCancel) {
			newFolderCancel.addEventListener("click", () => {
				newFolderForm.reset();
				newFolderForm.hidden = true;
			});
		}
	}

	signOutBtn.addEventListener("click", async () => {
		await session.logout();
		location.href = "/login";
	});

	if (sidebarToggle) { sidebarToggle.addEventListener("click", () => setSidebarOpen(true)); }
	if (sidebarClose) { sidebarClose.addEventListener("click", closeSidebar); }
	if (sidebarBackdrop) { sidebarBackdrop.addEventListener("click", closeSidebar); }
	document.addEventListener("keydown", (e) => {
		if (e.key === "Escape") { closeSidebar(); }
	});

	const setDropActive = (active) => {
		if (dropZone) { dropZone.classList.toggle("drag-over", active); }
	};

	// Stop the browser from treating a dropped file as a navigation outside the
	// drop zone. Without the window-level dragover handler some browsers show
	// their own "drop file here" overlay and keep it on screen.
	window.addEventListener("dragover", (e) => { e.preventDefault(); });
	window.addEventListener("drop", (e) => {
		e.preventDefault();
		setDropActive(false);
	});
	window.addEventListener("dragleave", (e) => {
		if (!e.relatedTarget) { setDropActive(false); }
	});
	window.addEventListener("blur", () => setDropActive(false));

	if (dropZone) {
		dropZone.addEventListener("dragenter", (e) => {
			e.preventDefault();
			e.stopPropagation();
			setDropActive(true);
		});
		dropZone.addEventListener("dragover", (e) => {
			e.preventDefault();
			e.stopPropagation();
			if (e.dataTransfer) { e.dataTransfer.dropEffect = "copy"; }
			setDropActive(true);
		});
		dropZone.addEventListener("dragleave", (e) => {
			e.preventDefault();
			// relatedTarget is null when the pointer leaves the window; otherwise
			// only clear when the pointer really left the drop zone (not a child).
			if (!e.relatedTarget || !dropZone.contains(e.relatedTarget)) {
				setDropActive(false);
			}
		});
		dropZone.addEventListener("dragend", () => setDropActive(false));

		dropZone.addEventListener("drop", async (e) => {
			e.preventDefault();
			e.stopPropagation();
			setDropActive(false);

			const files = e.dataTransfer && e.dataTransfer.files ? Array.from(e.dataTransfer.files) : [];
			if (!files.length) { return; }

			try {
				await uploadFiles(files);
			} catch (err) {
				showStatus(`Upload failed: ${errorMessage(err)}`, true);
			} finally {
				// Never leave the drag overlay/state active, even if the upload
				// request rejects or the folder refresh fails.
				setDropActive(false);
			}
		});
	}

	bindFileMenu();
	bindPreview();
}

/* ---------------- bootstrap ---------------- */

async function handleDisableOTP() {
	const errorEl = document.getElementById("setup-error");
	const res = await api("/api/v1/auth/otp/disable", { method: "POST", body: JSON.stringify({
		password: document.getElementById("password").value,
		totp_code: document.getElementById("current-totp").value.trim(),
	}) });
	if (res.ok) { await session.logout(); location.href = "/login"; return; }
	errorEl.textContent = errorMessage(res.data); errorEl.hidden = false;
}

document.addEventListener("DOMContentLoaded", async () => {
	document.getElementById("disable-otp")?.addEventListener("click", handleDisableOTP);
	initTheme();
	refreshIcons();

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
		if (!getToken()) { location.href = "/login"; return; }
		setupForm.addEventListener("submit", handleSetup);
		const confirmForm = document.getElementById("setup-confirm");
		if (confirmForm) { confirmForm.addEventListener("submit", handleSetupConfirm); }
		await loadSetupProfile();
		return;
	}
});
