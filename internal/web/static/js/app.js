// GoCloudEngine web UI. Authenticated requests use same-origin bearer tokens.

const session = CloudSession.create();

let currentFolderId = null; // null = root
let folderPath = []; // [{ id, name }] from root to the current folder
let statusTimer = null;
let menuSelection = null;
let fileDetailsTrigger = null;
let shareTrigger = null;
const activeTransfers = new Set();
const IMAGE_PREVIEW_BYTES = 16 * 1024 * 1024;
const PDF_PREVIEW_BYTES = 32 * 1024 * 1024;
const PDF_RANGE_BYTES = 64 * 1024;

function getToken() { const value = session.read(); return value ? value.access : null; }
/* ---------------- icons ---------------- */

function iconMarkup(name) {
	return `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><use href="/static/vendor/lucide.svg#${name}"></use></svg>`;
}

/* ---------------- focus and dialogs ---------------- */

let routeMotionTarget;

function cancelRouteMotion() {
	routeMotionTarget?.classList.remove("route-arrival");
}

function animateRouteHeading(heading) {
	cancelRouteMotion();
	// Commit the removal when the next route reuses this same heading.
	if (routeMotionTarget === heading) { heading.getAnimations(); }
	routeMotionTarget = heading;
	heading.classList.add("route-arrival");
}

function containTab(event) {
	if (event.key !== "Tab") { return; }
	const controls = [...event.currentTarget.querySelectorAll("a[href], button, input, select, summary, [tabindex]")]
		.filter((el) => el.tabIndex >= 0 && !el.disabled && el.getClientRects().length);
	const first = controls[0];
	const last = controls.at(-1);
	const active = document.activeElement;
	if (first && (!controls.includes(active) || active === (event.shiftKey ? first : last))) {
		event.preventDefault();
		(event.shiftKey ? last : first).focus();
	}
}

function showDialog(dialog) {
	if (dialog.open) { return; }
	dialog.hidden = false;
	dialog.inert = false;
	dialog.removeAttribute("aria-hidden");
	dialog.showModal();
	document.body.classList.add("modal-open");
}

function focusCurrentView(trigger) {
	const heading = document.querySelector("#file-browser:not([hidden]) #directory-heading, #home-panel:not([hidden]) #home-heading, #catalog-panel:not([hidden]) #catalog-heading, #route-panel:not([hidden]) #route-message");
	const target = trigger?.isConnected && !trigger.closest("[hidden], [inert]") ? trigger : heading;
	target?.focus({ preventScroll: true });
}

function hideDialog(dialog, trigger) {
	const wasOpen = dialog.open;
	if (wasOpen) { dialog.close(); }
	dialog.inert = true;
	dialog.setAttribute("aria-hidden", "true");
	dialog.hidden = true;
	if (wasOpen && !document.querySelector("dialog[open]")) {
		document.body.classList.remove("modal-open");
		focusCurrentView(trigger);
	}
}

function bindDialog(dialog, close) {
	dialog.addEventListener("keydown", containTab);
	dialog.addEventListener("cancel", (event) => {
		event.preventDefault();
		close();
	});
	dialog.addEventListener("click", (event) => {
		if (event.target === dialog) { close(); }
	});
}

/* ---------------- workspace sidebar ---------------- */

let desktopLayout;

function setSidebarOpen(open) {
	const sidebar = document.getElementById("sidebar");
	const content = document.getElementById("app-content");
	const backdrop = document.getElementById("sidebar-backdrop");
	const toggle = document.getElementById("sidebar-toggle");
	const close = document.getElementById("sidebar-close");
	const compact = !desktopLayout.matches;
	const wasOpen = sidebar.classList.contains("is-open");
	const focused = document.activeElement;
	open = compact && open;
	sidebar.classList.toggle("is-open", open);
	backdrop.classList.toggle("is-open", open);
	document.body.classList.toggle("sidebar-open", open);
	sidebar.inert = compact && !open;
	content.inert = open;
	toggle.setAttribute("aria-expanded", String(open));
	if (open) {
		sidebar.setAttribute("role", "dialog");
		sidebar.setAttribute("aria-modal", "true");
		if (!wasOpen) { close.focus(); }
	} else {
		sidebar.removeAttribute("role");
		sidebar.removeAttribute("aria-modal");
		if (!compact && (focused === toggle || focused === close)) {
			document.getElementById("files-home").focus();
		} else if (compact && (wasOpen || sidebar.contains(focused))) {
			toggle.focus();
		}
	}
}

function closeSidebar() { setSidebarOpen(false); }

/* ---------------- authenticated requests ---------------- */

const PUBLIC_AUTH_PATHS = new Set(["/api/v1/auth/login", "/api/v1/auth/refresh", "/api/v1/auth/logout"]);
const objectRoute = /^\/(files|folders)\/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$/i;
const adminRoutes = new Set(["/admin", "/admin/users", "/admin/storage", "/admin/security", "/admin/audit"]);
const settingsRoute = "/settings/2fa";
const settingsSections = new Set(["#general", "#preferences", "#two-factor", "#password-settings", "#api-keys"]);
let redirectingToLogin = false;
let observedEpoch;
let pageParked = false;
let reloadingSessionPage = false;

function reloadSessionPage() {
	if (pageParked || reloadingSessionPage) { return; }
	if (document.getElementById("file-browser")) { resetSelectionWorkspace(null); }
	closePreview();
	thumbnailObserver?.reset();
	if (typeof discardTransfers === "function") { discardTransfers(); }
	keySettings?.close();
	reloadingSessionPage = true;
	document.body.hidden = true;
	location.reload();
}

function reloadIfSessionChanged() {
	if (observedEpoch === undefined || observedEpoch === session.epoch()) { return false; }
	reloadSessionPage();
	return true;
}

window.addEventListener("storage", event => {
	if (event.key === "gce.session.epoch" || event.key === null) { reloadIfSessionChanged(); }
});
window.addEventListener("pagehide", () => {
	pageParked = true;
	if (typeof discardTransfers === "function") { discardTransfers(); }
	thumbnailObserver?.reset();
	closePreview();
	cancelRouteMotion();
});
window.addEventListener("pageshow", event => {
	if (!event.persisted) { return; }
	pageParked = reloadingSessionPage = false;
	// BFCache revives the old document and its JS closure. Reload this history
	// entry when credentials changed so bootstrap reads the current IndexedDB
	// record and renders fresh UI without consuming Back or Forward entries.
	if (reloadIfSessionChanged()) { return; }
	// A parked root can still be waiting for its initial profile and have no router yet.
	if (document.getElementById("app")?.hidden) { reloadSessionPage(); return; }
	if (document.getElementById("settings-nav")) {
		if (setupBusy || document.getElementById("password-change-form").hasAttribute("aria-busy") ||
			!document.getElementById("password-change-result").hidden || !document.getElementById("setup-success").hidden) {
			reloadSessionPage();
			return;
		}
		closeSetupDialog(false);
		void loadSetupProfile();
	}
});

const driveTitle = "My Drive";

function parseFileRoute(path) {
	if (path === "/") { return { path, view: "home" }; }
	if (path === "/files") { return { path, view: "files" }; }
	if (path === "/trash" || path === "/shares" || path === "/starred") { return { path, view: path.slice(1) }; }
	const match = objectRoute.exec(path);
	if (!match || (match[1] !== "files" && match[1] !== "folders")) { return null; }
	const id = match[2].toLowerCase();
	return { path: `/${match[1]}/${id}`, view: match[1] === "files" ? "file" : "folder", id };
}

function loginReturnPath(path) {
	if (!path) { return "/"; }
	if (path === settingsRoute || adminRoutes.has(path)) { return path; }
	if (path?.startsWith(settingsRoute) && settingsSections.has(path.slice(settingsRoute.length))) { return path; }
	return parseFileRoute(path)?.path ?? "/files";
}

function redirectToLogin(preserve = true) {
	if (location.pathname === "/login" || redirectingToLogin) { return; }
	if (document.getElementById("file-browser")) { resetSelectionWorkspace(null); }
	redirectingToLogin = true;
	cancelTransfers();
	closePreview();
	const app = document.getElementById("app");
	if (app) { app.hidden = true; }
	const admin = document.querySelector(".admin-shell");
	if (admin) { admin.hidden = true; }
	const section = location.pathname === settingsRoute && settingsSections.has(location.hash) ? location.hash : "";
	const target = preserve ? loginReturnPath(location.pathname + section) : null;
	location.replace(!target ? "/login" : `/login?${new URLSearchParams({ return: target })}`);
}

function abortError() { return new DOMException("Operation cancelled", "AbortError"); }
function checkAbort(signal) { if (signal?.aborted) { throw abortError(); } }
function cancelTransfers() {
	thumbnailObserver?.reset();
	if (typeof discardTransfers === "function") { discardTransfers(); }
	for (const controller of activeTransfers) { controller.abort(); }
}
function awaitAbortable(work, signal) {
    if (!signal) { return work; }
    return new Promise((resolve, reject) => {
        const abort = () => { signal.removeEventListener("abort", abort); reject(abortError()); };
        signal.addEventListener("abort", abort, {once:true});
        Promise.resolve(work).then(value => {
            signal.removeEventListener("abort", abort); resolve(value);
        }, error => { signal.removeEventListener("abort", abort); reject(error); });
        if (signal.aborted) { abort(); }
    });
}

async function fetchWithAuth(input, init = {}, checkOwner) {
    const {bodyFactory: suppliedFactory, ...options} = init;
    let bodyFactory = suppliedFactory;
    if (!bodyFactory && options.body instanceof FormData) {
        const entries = Array.from(options.body.entries());
        bodyFactory = () => { const body = new FormData(); for (const [key,value] of entries) { body.append(key,value); } return body; };
    }
    const make = () => {
        const attempt = bodyFactory ? {...options,body:bodyFactory()} : {...options};
        if (attempt.body instanceof FormData) {
            attempt.headers=new Headers(options.headers || (input instanceof Request ? input.headers : undefined));
            attempt.headers.delete("Content-Type"); // Let Request set the NEW boundary.
        }
        return new Request(input,attempt);
    };
    const request = make();
    // Retry only when the request can be rebuilt without buffering a stream.
    // Some browsers omit Request.body even when the caller supplied a body.
    const bodyless = request.method === "GET" || request.method === "HEAD" || request.body === null ||
        ((typeof input === "string" || input instanceof URL) && options.body == null);
    const replayable = bodyFactory || bodyless || typeof options.body === "string" ||
        options.body instanceof Blob || options.body instanceof URLSearchParams;
    return authenticatedRequest(request.url, request.signal, replayable, (access, retry) => {
        checkOwner?.();
        const attempt = retry ? make() : request;
        if (access) { attempt.headers.set("Authorization", `Bearer ${access}`); }
        const pending = fetch(attempt);
        if (!checkOwner || retry) { return pending; }
        // Preview never consumes a challenge body, including during shared refresh.
        return pending.then(response => {
            if (response.status === 401) { void response.body?.cancel().catch(() => {}); }
            return response;
        });
    });
}

async function authenticatedRequest(url, signal, replayable, send) {
    const target = new URL(url, window.location.origin);
    if (target.origin !== window.location.origin) { throw new Error("Cross-origin authenticated request rejected"); }
    const isPublicAuth = PUBLIC_AUTH_PATHS.has(target.pathname);
    const originalSession = session.read();
    checkAbort(signal);
    const response = await send(isPublicAuth ? null : originalSession?.access, false);
    if (response.status !== 401 || isPublicAuth || !replayable) { return response; }
    checkAbort(signal);
    if (session.read()?.epoch !== originalSession?.epoch) { return response; }
    let updated;
    try { updated = await awaitAbortable(session.refresh(originalSession), signal); }
    catch (error) { checkAbort(signal); redirectToLogin(); return response; }
    checkAbort(signal);
    if (session.read()?.epoch !== originalSession?.epoch) { return response; }
    return send(updated.access, true); // One auth retry; network/timeout errors are never replayed.
}

async function api(path, options = {}) {
	const headers = { ...(options.headers || {}) };
	if (options.bodyFactory || options.body instanceof FormData) {
		// Let the browser set the multipart boundary.
	} else {
		headers["Content-Type"] = "application/json";
	}
	const res = await fetchWithAuth(path, { ...options, headers });
	let data = null;
	const text = await res.text();
	if (text) { try { data = JSON.parse(text); } catch { /* non-JSON body */ } }
	return { status: res.status, ok: res.ok, data, code: res.headers.get("X-Upload-Error-Code") };
}

function errorMessage(err) {
	if (err && err.error && err.error.message) { return err.error.message; }
	if (err && err.message) { return err.message; }
	return "Something went wrong";
}

function showStatus(msg, isError) {
	const el = document.getElementById("status");
	if (!el) { return; }
	if (!el.hidden) {
		el.classList.remove("status-arrival");
		el.getAnimations();
	}
	const announcement = document.getElementById("status-announcement");
	el.textContent = msg;
	el.classList.toggle("error", !!isError);
	el.hidden = false;
	el.classList.add("status-arrival");
	announcement.textContent = msg;
	if (statusTimer) { clearTimeout(statusTimer); }
	statusTimer = setTimeout(() => {
		el.classList.remove("status-arrival");
		el.hidden = true;
		announcement.textContent = "";
		statusTimer = null;
	}, isError ? 6000 : 3500);
}

/* ---------------- login ---------------- */

const invalidCredentialsMessage = "invalid email or password";
const invalidOTPMessage = "Code invalid, expired or already used. Try a fresh code.";

function continueAfterSignIn() {
	location.replace(loginReturnPath(new URLSearchParams(location.search).get("return")));
}

async function continueIfSignedIn() {
	const current = session.read();
	if (!current) { return false; }
	// A stale link to /login must not run a sign-in or refresh against the
	// session that replaced the one on the old page.
	const profile = await fetch("/api/v1/me", {
		headers: { Authorization: `Bearer ${current.access}` },
		signal: AbortSignal.timeout(5000),
	}).catch(() => null);
	if (!profile?.ok || pageParked || current.epoch !== session.epoch()) { return false; }
	continueAfterSignIn();
	return true;
}

function showFormError(element, message) {
	element.querySelector("span").textContent = message;
	element.hidden = false;
}

function localizedText(en, ru) {
	return document.documentElement.lang === "ru" ? ru : en;
}

function maskLoginPassword() {
	document.getElementById("password").type = "password";
	document.getElementById("show-password").setAttribute("aria-pressed", "false");
}

function setLoginButtonLabel(label) {
	const button = document.getElementById("login-submit");
	const text = button ? button.querySelector("span") : null;
	if (text) { text.textContent = label; }
}

let replacingPassword = false;

function setLoginStep(twoFactor, passwordChange = false) {
	replacingPassword = passwordChange;
	maskLoginPassword();
	document.getElementById("totp-group").classList.toggle("hidden", !twoFactor);
	document.getElementById("login-instructions").hidden = !twoFactor;
	document.getElementById("login-back").hidden = !twoFactor && !passwordChange;
	for (const id of ["login-credentials", "login-help", "login-welcome"]) {
		document.getElementById(id).hidden = twoFactor || passwordChange;
	}
	document.getElementById("password-change-group").hidden = !passwordChange;
	document.getElementById("password-change-instructions").hidden = !passwordChange;
	document.getElementById("login-title").textContent = passwordChange ? localizedText("Change temporary password", "Смена временного пароля") :
		twoFactor ? localizedText("Two-factor authentication", "Двухфакторная аутентификация") : localizedText("Sign in", "Вход в аккаунт");
	setLoginButtonLabel(passwordChange ? localizedText("Set password and sign in", "Сохранить пароль и войти") :
		twoFactor ? localizedText("Verify code", "Проверить код") : localizedText("Sign in", "Войти"));
	const field = document.getElementById("totp");
	const newPassword = document.getElementById("new-password");
	field.required = twoFactor;
	newPassword.required = passwordChange;
	if (twoFactor) { field.focus(); }
	else if (passwordChange) { newPassword.focus(); }
}

async function handleLogin(e) {
	e.preventDefault();
	const submit = document.getElementById("login-submit");
	if (submit.disabled) { return; }
	const back = document.getElementById("login-back");
	const errorEl = document.getElementById("login-error");
	errorEl.hidden = true;
	const emailField = document.getElementById("email");
	const passwordField = document.getElementById("password");
	const newPassword = document.getElementById("new-password");
	const totpField = document.getElementById("totp");
	const email = emailField.value.trim();
	const password = passwordField.value;
	maskLoginPassword();
	const totp = totpField.value.trim();

	let res;
	const focusBeforeSubmit = document.activeElement;
	// Keep the credentials and challenge step paired while a response is pending.
	submit.disabled = back.disabled = true;
	const fields = [emailField, passwordField, newPassword, totpField];
	for (const field of fields) { field.readOnly = true; }
	try {
		res = replacingPassword
			? await session.completePasswordChange({ email, temporary_password: password, new_password: newPassword.value, totp_code: totp })
			: await session.login({ email, password, totp_code: totp });
	} catch {
		showFormError(errorEl, localizedText("Sign in could not complete. Please try again.", "Не удалось войти. Попробуйте ещё раз."));
		return;
	} finally {
		submit.disabled = back.disabled = false;
		for (const field of fields) { field.readOnly = false; }
		if (document.activeElement === document.body && focusBeforeSubmit === submit) { submit.focus(); }
	}
	if (res.ok) {
		passwordField.value = newPassword.value = totpField.value = "";
		submit.disabled = back.disabled = true;
		continueAfterSignIn();
		return;
	}

	const code = res.data && res.data.error ? res.data.error.code : "";
	const group = document.getElementById("totp-group");
	const totpVisible = group && !group.classList.contains("hidden");

	if (!replacingPassword && code === "password_change_required") {
		totpField.value = "";
		setLoginStep(false, true);
		return;
	}
	if (res.status === 401 && code === "invalid_otp") {
		if (!totpVisible) {
			setLoginStep(true, replacingPassword);
			if (!totp) { return; }
		}
		showFormError(errorEl, localizedText(invalidOTPMessage, "Код неверный, просрочен или уже использован. Введите новый код."));
		totpField.focus();
		totpField.select();
	} else {
		const message = errorMessage(res.data);
		showFormError(errorEl, code === "unauthorized" && message === invalidCredentialsMessage
			? localizedText("Incorrect email or password.", "Неверная почта или пароль.") : message);
	}
}

/* ---------------- account settings ---------------- */

let keySettings;

function bindKeySettings() {
	const get = id => document.getElementById(id);
	const text = localizedText;
	const path = "/api/v1/me/api-keys";
	const dialog = get("key-dialog"), form = get("key-form"), list = get("keys-list");
	const secret = get("key-value"), notice = get("key-notice"), status = get("keys-status");
	const otp = get("key-otp"), create = get("key-new"), submit = get("key-submit");
	const revoke = get("key-revoke"), copy = get("key-copy"), dismiss = get("key-close");
	const labels = new Map([...form.querySelectorAll("input[type=checkbox]")].map(input => [input.value, input.parentElement.textContent]));
	const states = { active: text("Active", "Активен"), expired: text("Expired", "Истёк"), revoked: text("Revoked", "Отозван") };
	const formatter = new Intl.DateTimeFormat(document.documentElement.lang, { dateStyle: "medium", timeStyle: "short" });
	let trigger, target, request = 0, generation = 0;
	function close() {
		generation++;
		form.reset();
		secret.textContent = notice.textContent = "";
		target = null;
		hideDialog(dialog, trigger);
	}
	function open(button, item) {
		trigger = button;
		target = item;
		generation++;
		form.hidden = submit.hidden = !!item;
		get("key-warning").hidden = revoke.hidden = !item;
		get("key-once").hidden = copy.hidden = true;
		submit.disabled = revoke.disabled = false;
		dismiss.textContent = text("Cancel", "Отмена");
		get("key-title").textContent = item ? text("Revoke API key?", "Отозвать API-ключ?") : text("Create API key", "Создать API-ключ");
		if (item) {
			get("key-warning").textContent = text(
				`“${item.name}” will stop working immediately. Pending uploads will be cancelled.`,
				`Ключ «${item.name}» сразу перестанет работать. Незавершённые загрузки будут отменены.`);
		}
		showDialog(dialog);
		(item ? dismiss : get("key-name")).focus();
	}
	function element(tag, value, style) {
		const el = document.createElement(tag);
		if (value) { el.textContent = value; }
		if (style) { el.className = style; }
		return el;
	}
	function card(item) {
		const entry = element("article", "", "key-entry");
		const head = element("header");
		head.append(element("h3", item.name), element("small", states[item.status], item.status));
		if (item.status === "active") {
			const button = element("button", text("Revoke", "Отозвать"), "btn btn-ghost");
			button.addEventListener("click", () => open(button, item));
			head.append(button);
		}
		const badges = element("div", "", "key-badges");
		for (const name of item.permissions) { badges.append(element("span", labels.get(name))); }
		const facts = element("dl");
		for (const [label, stamp] of [
			[text("Created", "Создан"), item.created_at],
			item.revoked_at ? [text("Revoked", "Отозван"), item.revoked_at] : [text("Expires", "Действует до"), item.expires_at],
			[text("Last used", "Последний вызов"), item.last_used_at],
		]) {
			const field = element("div");
			field.append(element("dt", label), element("dd", stamp ? formatter.format(new Date(stamp)) : text("Never", "Ни разу")));
			facts.append(field);
		}
		entry.append(head, badges, facts);
		return entry;
	}
	async function refresh() {
		if (get("api-keys").hidden || pageParked || !otp.dataset.ready) { return; }
		const seq = ++request;
		status.textContent = text("Loading…", "Загрузка…");
		const result = await api(path, { cache: "no-store" }).catch(() => null);
		if (seq !== request || pageParked || reloadIfSessionChanged()) { return; }
		if (!result?.ok) {
			status.textContent = text("Could not load API keys. Reload to try again.", "Не удалось получить ключи. Обновите страницу.");
			return;
		}
		const items = result.data.items;
		list.replaceChildren(...items.map(card));
		status.textContent = items.length ? "" : text("No API keys yet.", "Пока нет API-ключей.");
		create.disabled = items.filter(item => item.status === "active").length >= 20;
		if (create.disabled) {
			status.textContent = text("20 active keys. Revoke a key to create another.", "Уже есть 20 активных ключей. Отзовите один, чтобы создать новый.");
		}
	}
	create.addEventListener("click", () => open(create));
	bindDialog(dialog, close);
	dismiss.addEventListener("click", close);
	window.addEventListener("pagehide", close);
	document.addEventListener("visibilitychange", () => {
		if (document.hidden && dialog.open) { close(); }
		else if (!document.hidden && !dialog.open) { void refresh(); }
	});
	copy.addEventListener("click", async () => {
		const seq = generation;
		try {
			await navigator.clipboard.writeText(secret.textContent);
			if (generation === seq) { copy.textContent = text("Copied", "Скопировано"); }
		} catch {
			if (generation === seq) { notice.textContent = text("Select and copy the key manually.", "Выделите и скопируйте ключ вручную."); }
		}
	});
	revoke.addEventListener("click", async () => {
		const seq = generation;
		revoke.disabled = true;
		const result = await api(path + "/" + target.id, { method: "DELETE" }).catch(() => null);
		if (seq !== generation || reloadIfSessionChanged()) { return; }
		revoke.disabled = false;
		if (result?.ok) { close(); create.focus(); }
		else { notice.textContent = text("Could not confirm revocation. Check the list.", "Не удалось подтвердить отзыв. Проверьте список."); }
		void refresh();
	});
	form.addEventListener("submit", async event => {
		event.preventDefault();
		if (submit.disabled || form.hidden || reloadIfSessionChanged()) { return; }
		const permissions = [...form.querySelectorAll("input:checked")].map(input => input.value);
		const name = get("key-name").value.trim();
		if (!name || !permissions.length) {
			notice.textContent = text("Enter a name and select permissions.", "Укажите название и выберите права.");
			return;
		}
		const seq = generation;
		submit.disabled = true;
		notice.textContent = "";
		let response, data;
		try {
			// Creation must never be replayed after a lost response or a 401.
			response = await fetch(path, {
				method: "POST", cache: "no-store", redirect: "error", signal: AbortSignal.timeout(15000),
				headers: { Authorization: "Bearer " + getToken(), "Content-Type": "application/json" },
				body: JSON.stringify({ request_id: crypto.randomUUID(), name, permissions,
					expires_in_days: Number(get("key-days").value), current_password: get("key-password").value,
					...(otp.required ? { totp_code: otp.value } : {}) }),
			});
			data = await response.json();
		} catch { response = null; }
		if (seq !== generation || reloadIfSessionChanged() || pageParked || document.hidden) { return; }
		get("key-password").value = otp.value = "";
		if (response?.status === 201 && data?.key) {
			form.reset();
			form.hidden = submit.hidden = true;
			get("key-title").textContent = text("Your new API key", "Новый API-ключ");
			get("key-once").hidden = copy.hidden = false;
			secret.textContent = data.key;
			copy.textContent = text("Copy key", "Скопировать");
			dismiss.textContent = text("Done", "Готово");
			copy.focus();
			void refresh();
		} else if (!response || response.status >= 500 || response.status === 409) {
			notice.textContent = text("Check the key list before trying again. Revoke any key you couldn’t save.",
				"Проверьте список перед новой попыткой. Отзовите ключ, если не удалось его сохранить.");
			void refresh();
		} else {
			submit.disabled = false;
			notice.textContent = response.status === 429 ? text("Too many attempts. Try later.", "Слишком много попыток. Попробуйте позже.") :
				text("Check your password and any required code. Sign in again if your session expired.",
					"Проверьте пароль и код, если он нужен. Если сеанс истёк, войдите снова.");
		}
	});
	return {
		close, refresh,
		profile(enabled) {
			otp.closest("label").hidden = otp.disabled = !enabled;
			otp.required = enabled;
			otp.dataset.ready = "yes";
			void refresh();
		},
	};
}

function bindSettingsNavigation() {
	const nav = document.getElementById("settings-nav");
	const categories = [...nav.querySelectorAll("a")].map((link) => ({
		link,
		panel: document.getElementById(link.hash.slice(1)),
	}));
	const revealCurrent = () => {
		if (nav.scrollWidth <= nav.clientWidth) { return; }
		const strip = nav.getBoundingClientRect();
		const tab = nav.querySelector('[aria-current="page"]').getBoundingClientRect();
		if (tab.left < strip.left) { nav.scrollLeft -= Math.ceil(strip.left - tab.left); }
		else if (tab.right > strip.right) { nav.scrollLeft += Math.ceil(tab.right - strip.right); }
	};
	let activeHash;
	const showCategory = (focus = false) => {
		const hash = settingsSections.has(location.hash) ? location.hash : "#two-factor";
		const changed = hash !== activeHash;
		activeHash = hash;
		for (const { link, panel } of categories) {
			const active = link.hash === hash;
			panel.hidden = !active;
			if (active) {
				link.setAttribute("aria-current", "page");
			} else {
				link.removeAttribute("aria-current");
			}
		}
		if (changed) {
			revealCurrent();
			if (hash === "#api-keys") { void keySettings.refresh(); }
			else { keySettings.close(); }
		}
		if (focus) {
			const heading = document.getElementById(hash.slice(1)).querySelector("h2");
			heading.focus({ preventScroll: true });
			if (changed) { animateRouteHeading(heading); }
		}
	};
	nav.addEventListener("click", (event) => {
		const link = event.target.closest("a");
		if (!link || event.button || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) { return; }
		event.preventDefault();
		if (location.hash !== link.hash) { history.pushState(null, "", link.hash); }
		showCategory(true);
	});
	window.addEventListener("hashchange", () => showCategory(true));
	showCategory();
	void document.fonts.ready.then(revealCurrent);
}

let settingsRequest = 0;

function startPage(profile) {
	return profile?.start_page === "files" ? "files" : "home";
}

function showStartPage(page, message, failed = false, busy = false) {
	const group = document.getElementById("start-page");
	for (const input of group.elements) { input.checked = input.value === page; }
	group.disabled = busy || !page;
	const status = document.getElementById("start-page-status");
	status.classList.toggle("is-error", failed);
	status.textContent = message;
}

async function saveStartPage(event) {
	const group = event.currentTarget;
	if (group.disabled) { return; }
	if (!session.read()) { redirectToLogin(); return; }
	const page = event.target.value;
	const request = ++settingsRequest;
	showStartPage(page, localizedText("Saving…", "Сохранение…"), false, true);
	const response = await api("/api/v1/me/preferences", {
		method: "PATCH",
		body: JSON.stringify({ start_page: page }),
		signal: AbortSignal.timeout(15000),
	}).catch(() => null);
	if (request !== settingsRequest || pageParked || reloadIfSessionChanged()) { return; }
	let saved = page;
	if (!response?.ok) {
		// A lost response can follow a committed write. Read the actual selection.
		const profile = await readProfile();
		if (request !== settingsRequest || pageParked || reloadIfSessionChanged()) { return; }
		saved = profile && startPage(profile);
	}
	if (saved === page) {
		showStartPage(saved, localizedText("Start page saved.", "Стартовая страница сохранена."));
	} else if (saved) {
		showStartPage(saved, localizedText("Could not save your start page. Try again.", "Не удалось сохранить стартовую страницу. Попробуйте ещё раз."), true);
	} else {
		showStartPage(null, localizedText("Could not confirm the change. Reload to check your start page.", "Не удалось подтвердить изменение. Обновите страницу для проверки."), true);
	}
	if (document.activeElement === document.body) { group.querySelector(":checked")?.focus(); }
}

async function loadSetupProfile() {
	const request = ++settingsRequest;
	showStartPage(null, localizedText("Loading…", "Загрузка…"));
	const passwordForm = document.getElementById("password-change-form");
	const passwordSubmit = passwordForm.querySelector("button");
	document.getElementById("setup-actions").hidden = passwordForm.hidden = true;
	document.getElementById("password-change-status").hidden = false;
	// Firefox can restore a previously enabled button after reload.
	passwordSubmit.disabled = true;
	const profile = await readProfile();
	if (request !== settingsRequest || pageParked || reloadIfSessionChanged()) { return; }
	if (profile) {
		showStartPage(startPage(profile), localizedText("Changes are saved automatically.", "Изменения сохраняются автоматически."));
	} else {
		showStartPage(null, localizedText("Could not load preferences. Reload to try again.", "Не удалось загрузить настройки. Обновите страницу."), true);
	}
	const state = document.getElementById("setup-state");
	if (profile) {
		document.getElementById("setup-account").textContent = profile.email || "—";
		const role = profile.role === "admin" ? "Administrator" : profile.role === "user" ? "User" : "—";
		document.getElementById("settings-role").textContent = role;
		const { usage, limit } = profileStorage(profile);
		for (const [id, value] of [["settings-used", usage], ["settings-quota", limit]]) {
			const field = document.getElementById(id);
			field.textContent = value.text;
			if (value.exact) { field.title = value.exact; }
		}
	}
	const enabled = profile?.totp_enabled;
	const passwordStatus = document.getElementById("password-change-status");
	if (typeof enabled !== "boolean") {
		document.getElementById("keys-status").textContent = localizedText("Reload to check your account.", "Обновите страницу для проверки аккаунта.");
		state.dataset.state = "error";
		passwordStatus.textContent = state.textContent = "Status unavailable. Reload to try again.";
		return;
	}

	keySettings.profile(enabled);
	const passwordCode = document.getElementById("change-totp");
	passwordCode.closest("label").hidden = passwordCode.disabled = !enabled;
	passwordCode.required = enabled;
	passwordSubmit.disabled = false;
	passwordStatus.hidden = true;
	passwordForm.hidden = false;

	const code = document.getElementById("current-totp");
	code.closest("label").hidden = code.disabled = !enabled;
	code.required = enabled;
	document.getElementById("disable-otp").hidden = !enabled;
	document.getElementById("setup-enroll").textContent = enabled ? "Replace authenticator" : "Enable 2FA";
	state.dataset.state = enabled ? "enabled" : "disabled";
	state.textContent = enabled ? "Enabled" : "Disabled";
	document.getElementById("setup-actions").hidden = false;
}

function finishPasswordChange(form, message, freshCode = false) {
	form.reset();
	form.hidden = true;
	const result = document.getElementById("password-change-result");
	const status = document.getElementById("password-change-message");
	status.textContent = message;
	document.getElementById("password-change-fresh-code").hidden = !freshCode;
	result.hidden = false;
	status.focus();
}

async function handlePasswordChange(event) {
	event.preventDefault();
	const form = event.currentTarget;
	const button = form.querySelector("button");
	if (form.hidden || button.disabled) { return; }
	const current = document.getElementById("change-current-password");
	const password = document.getElementById("change-new-password");
	const confirm = document.getElementById("change-confirm-password");
	const otp = document.getElementById("change-totp");
	const error = document.getElementById("password-change-error");
	const inputs = [current, password, confirm, otp];
	error.hidden = true;
	for (const input of inputs) { input.removeAttribute("aria-invalid"); }
	if (password.value !== confirm.value) {
		showFormError(error, "New passwords do not match.");
		confirm.setAttribute("aria-invalid", "true");
		confirm.focus();
		return;
	}
	const originalSession = session.read();
	if (!originalSession) {
		finishPasswordChange(form, "Your session ended. Sign in to change your password.");
		return;
	}

	button.disabled = true;
	button.textContent = "Changing password…";
	form.setAttribute("aria-busy", "true");
	for (const input of inputs) { input.readOnly = true; }
	let response, problem;
	try {
		// Send once. A lost response can follow a committed password change.
		response = await fetch("/api/v1/auth/password/change", {
			method: "POST",
			headers: { "Content-Type": "application/json", Authorization: `Bearer ${originalSession.access}` },
			body: JSON.stringify({
				current_password: current.value,
				new_password: password.value,
				...(otp.required ? { totp_code: otp.value } : {}),
			}),
			redirect: "error",
			signal: AbortSignal.timeout(15000),
		});
		if (response.status !== 204) { problem = (await response.json()).error; }
	} catch { response = null; }
	finally {
		button.textContent = "Change password";
		form.removeAttribute("aria-busy");
		for (const input of inputs) { input.readOnly = false; }
	}

	if (reloadIfSessionChanged()) { return; }
	if (response?.status === 204) {
		form.reset();
		await session.discard(originalSession);
		if (pageParked || reloadingSessionPage) { return; }
		finishPasswordChange(form, "Password changed. All sessions were signed out.", otp.required);
		return;
	}
	if (pageParked) { return; }
	if (!problem?.code || response.status >= 500 || response.status === 408) {
		finishPasswordChange(form, "We couldn’t confirm the password change. Sign in to check which password works.");
		return;
	}
	if (response.status === 401 && problem.code === "unauthorized") {
		finishPasswordChange(form, "Your session ended. Sign in to change your password.");
		return;
	}
	const field = { invalid_current_password: current, invalid_otp: otp, validation_error: password }[problem.code];
	const message = {
		invalid_current_password: "Incorrect current password.",
		invalid_otp: invalidOTPMessage,
		rate_limited: "Too many attempts. Wait a moment and try again.",
		validation_error: problem.message,
	}[problem.code];
	showFormError(error, message || "Could not change your password. Please try again.");
	button.disabled = false;
	if (field) { field.setAttribute("aria-invalid", "true"); }
	(field || button).focus();
}

function setupErrorMessage(res, fallback) {
	if (!res?.data) { return fallback; }
	const message = errorMessage(res.data);
	const code = res.data.error?.code;
	if (code === "unauthorized" && message === invalidCredentialsMessage) { return "Incorrect password."; }
	if (code === "invalid_otp") { return invalidOTPMessage; }
	return message;
}

let setupTrigger;
let setupBusy = false;

function openSetupDialog(e) {
	setupTrigger = e.currentTarget;
	const label = setupTrigger.textContent;
	document.getElementById("setup-dialog-title").textContent = label;
	const submit = document.querySelector('#setup-form [type="submit"]');
	submit.textContent = label;
	submit.classList.toggle("btn-danger", setupTrigger.id === "disable-otp");
	showDialog(document.getElementById("setup-dialog"));
	document.getElementById("password").focus();
}

function closeSetupDialog(restoreFocus = true) {
	const dialog = document.getElementById("setup-dialog");
	if (setupBusy || !dialog.open) { return; }
	hideDialog(dialog, restoreFocus ? setupTrigger : null);
	setupTrigger = null;
	const form = document.getElementById("setup-form");
	form.reset();
	form.hidden = false;
	document.getElementById("setup-confirm").reset();
	document.getElementById("setup-step").hidden = true;
	document.getElementById("setup-manual").open = false;
	document.getElementById("setup-error").hidden = true;
	document.getElementById("setup-confirm-error").hidden = true;
	document.getElementById("setup-copy-status").textContent = "";
	document.getElementById("qr-container").replaceChildren();
	document.getElementById("secret-value").textContent = "";
	document.getElementById("otpauth-url").textContent = "";
}

async function submitSetupRequest(form, action, body) {
	const dialog = form.closest("dialog");
	const buttons = dialog.querySelectorAll("button");
	const inputs = form.querySelectorAll("input");
	const focused = document.activeElement;
	setupBusy = true;
	form.setAttribute("aria-busy", "true");
	for (const button of buttons) { button.disabled = true; }
	for (const input of inputs) { input.readOnly = true; }
	try {
		return await api(`/api/v1/auth/otp/${action}`, { method: "POST", body: JSON.stringify(body) });
	} catch {
		return null;
	} finally {
		setupBusy = false;
		form.removeAttribute("aria-busy");
		for (const button of buttons) { button.disabled = false; }
		for (const input of inputs) { input.readOnly = false; }
		if (!dialog.contains(document.activeElement) && form.contains(focused)) { focused.focus(); }
	}
}

async function copySetupValue(e) {
	const detail = document.getElementById(e.currentTarget.dataset.copyTarget);
	const status = document.getElementById("setup-copy-status");
	const value = detail.textContent;
	if (!value) { return; }
	status.textContent = "";
	try {
		await navigator.clipboard.writeText(value);
		if (detail.textContent === value) { status.textContent = "Copied."; }
	} catch {
		if (detail.textContent !== value || !detail.closest("details").open) { return; }
		const range = document.createRange();
		range.selectNodeContents(detail);
		const selection = window.getSelection();
		selection.removeAllRanges();
		selection.addRange(range);
		status.textContent = "Copy the selected text.";
	}
}

async function handleSetup(e) {
	e.preventDefault();
	const form = e.currentTarget;
	if (setupBusy || !setupTrigger || form.hidden) { return; }
	const disable = setupTrigger.id === "disable-otp";
	const errorEl = document.getElementById("setup-error");
	errorEl.hidden = true;

	const originalSession = session.read();
	if (!originalSession) { reloadSessionPage(); return; }
	const res = await submitSetupRequest(form, disable ? "disable" : "setup", {
		password: document.getElementById("password").value,
		totp_code: document.getElementById("current-totp").value.trim(),
	});
	if (reloadIfSessionChanged()) { return; }
	if (disable && res?.ok) {
		document.getElementById("setup-actions").hidden = true;
		closeSetupDialog(false);
		await session.discard(originalSession);
		if (!pageParked && !reloadingSessionPage) { redirectToLogin(false); }
		return;
	}
	if (pageParked) { return; }
	if (!res?.ok) {
		const fallback = disable ? "Could not disable two-factor authentication. Please try again."
			: "Two-factor setup failed. Please try again.";
		showFormError(errorEl, setupErrorMessage(res, fallback));
		return;
	}
	const setup = res.data;
	if (!setup || !setup.otp_qr_code) {
		showFormError(errorEl, "Two-factor setup returned an invalid response.");
		return;
	}
	const qr = new Image(256, 256);
	qr.id = "qr";
	qr.alt = "TOTP QR code";
	const png = Uint8Array.from(atob(setup.otp_qr_code), (byte) => byte.charCodeAt(0));
	const qrURL = URL.createObjectURL(new Blob([png], { type: "image/png" }));
	const releaseQR = () => URL.revokeObjectURL(qrURL);
	qr.addEventListener("load", releaseQR, { once: true });
	qr.addEventListener("error", releaseQR, { once: true });
	qr.src = qrURL;
	document.getElementById("qr-container").replaceChildren(qr);
	document.getElementById("secret-value").textContent = setup.otp_secret;
	document.getElementById("otpauth-url").textContent = setup.otpauth_url;

	form.reset();
	form.hidden = true;
	document.getElementById("setup-step").hidden = false;
	document.getElementById("setup-code").focus();
}

async function handleSetupConfirm(e) {
	e.preventDefault();
	if (setupBusy || !setupTrigger || document.getElementById("setup-step").hidden) { return; }
	const errorEl = document.getElementById("setup-confirm-error");
	errorEl.hidden = true;
	const code = document.getElementById("setup-code").value;

	const originalSession = session.read();
	if (!originalSession) { reloadSessionPage(); return; }
	const res = await submitSetupRequest(e.currentTarget, "confirm", { code });
	if (reloadIfSessionChanged()) { return; }
	if (res?.ok) {
		document.getElementById("setup-actions").hidden = true;
		closeSetupDialog(false);
		await session.discard(originalSession);
		if (pageParked || reloadingSessionPage) { return; }
		document.getElementById("setup-state").textContent = "Enabled";
		const success = document.getElementById("setup-success");
		success.hidden = false;
		success.focus();
	} else if (!pageParked) {
		showFormError(errorEl, setupErrorMessage(res, "Two-factor confirmation failed. Please try again."));
	}
}

/* ---------------- files ---------------- */

const listings = {};

async function requestListPage(kind, folderId, cursor, signal) {
	const parent = kind === "folder" ? "parent_id" : "folder_id";
	const limit = kind === "folder" ? "200" : "100";
	const query = new URLSearchParams({ [parent]: folderId || "", limit });
	if (cursor) { query.set("cursor", cursor); }
	const { ok, data } = await api(`/api/v1/${kind}s?${query}`, { signal });
	if (!ok) { throw new Error(errorMessage(data)); }
	if (!Array.isArray(data?.items)) { throw new Error("Invalid list response"); }
	return data;
}

function updateListing(kind, page) {
	const more = document.getElementById(`${kind}-more`);
	const retry = document.getElementById(`${kind}-retry`);
	const feedback = document.getElementById(`${kind}-feedback`);
	const action = page.loaded ? "load more" : "load";
	if (more) {
		more.hidden = !page.cursor;
		more.disabled = page.loading;
		more.textContent = page.error ? `Retry loading more ${kind}s` : `Show more ${kind}s`;
	}
	if (retry) { retry.hidden = page.loaded || !page.error; }
	if (feedback) {
		feedback.textContent = page.loading
			? `Loading ${page.loaded ? "more " : ""}${kind}s…`
			: page.error ? `Could not ${action} ${kind}s. ${page.error}` : "";
		feedback.hidden = !feedback.textContent;
		feedback.classList.toggle("error", Boolean(page.error));
	}
	document.getElementById(`${kind}-list`)?.setAttribute("aria-busy", String(page.loading));
	const section = document.getElementById(`${kind}-section`);
	if (section) {
		const hidden = confirmedEmpty(page);
		if (hidden && section.contains(document.activeElement)) {
			document.getElementById("directory-heading").focus({ preventScroll: true });
		}
		section.hidden = hidden;
	}
	const empty = document.getElementById("directory-empty");
	if (empty) {
		empty.hidden = !["folder", "file"].every((key) =>
			listings[key]?.folderId === currentFolderId && confirmedEmpty(listings[key]));
	}
}

function confirmedEmpty(page) {
	return page?.loaded && !page.loading && !page.error && !page.cursor && page.ids.size === 0;
}

async function loadCatalogPage(kind, restoreFocus) {
	const page = listings[kind];
	if (!page || page.loading || (page.loaded && !page.cursor)) { return; }
	const current = () => listings[kind] === page && page.folderId === currentFolderId &&
		!page.controller.signal.aborted && page.epoch === session.read()?.epoch;
	const append = page.loaded;
	const cursor = page.cursor;
	const focused = document.activeElement;
	const controlsFocused = focused?.id === `${kind}-more` || focused?.id === `${kind}-retry`;
	const list = document.getElementById(`${kind}-list`);
	const heading = document.getElementById(`${kind}s-heading`);
	page.loading = true;
	page.error = "";
	updateListing(kind, page);
	let firstNewCard;
	try {
		const data = await requestListPage(kind, page.folderId, cursor, page.controller.signal);
		if (!current()) { return; }
		const items = data.items.filter((item) => {
			if (page.ids.has(item.id)) { return false; }
			page.ids.add(item.id);
			return true;
		});
		const offset = list?.childElementCount ?? 0;
		renderCards(kind, items, list);
		list?.classList.toggle("dense-grid", page.ids.size >= 100);
		firstNewCard = items.length ? list?.children[offset] : null;
		page.loaded = true;
		page.cursor = data.next_cursor || null;
		setCount(`${kind}-count`, page.ids.size);
	} catch (error) {
		if (current()) { page.error = errorMessage(error); }
	} finally {
		if (current()) {
			page.loading = false;
			updateListing(kind, page);
			list?.dispatchEvent(new CustomEvent("listing-change", { bubbles: true, detail: { page } }));
			const active = document.activeElement;
			if (restoreFocus && active === heading) {
				list?.querySelector(`[data-id="${CSS.escape(restoreFocus.id)}"] ${restoreFocus.control}`)?.focus({ preventScroll: true });
			} else if (controlsFocused && (active === focused || active === document.body)) {
				const retry = document.getElementById(`${kind}-${append ? "more" : "retry"}`);
				const target = page.error ? retry : firstNewCard?.querySelector(".card-open, [data-action=menu]")
					|| (confirmedEmpty(page) ? document.getElementById("directory-heading") : heading);
				target?.focus();
			}
		}
	}
}

function reloadListing(kind, folderId, preserveFocus = false) {
	if (baseView !== "files" || currentFolderId !== folderId) { return; }
	const list = document.getElementById(`${kind}-list`);
	if (menuSelection?.kind === kind) { closeItemMenu(preserveFocus); }
	const focused = document.activeElement;
	let restoreFocus;
	if (preserveFocus && list?.contains(focused)) {
		const id = focused.closest(".file-card")?.dataset.id;
		if (id) {
			const control = focused.matches("summary") ? "summary" : focused.matches(".card-open") ? ".card-open" : "[data-action=menu]";
			restoreFocus = { id, control };
		}
		document.getElementById(`${kind}s-heading`)?.focus({ preventScroll: true });
	}
	listings[kind]?.controller.abort();
	if (kind === "file") { thumbnailObserver?.clear("files"); }
	list?.classList.remove("dense-grid");
	const page = { folderId, epoch: session.read()?.epoch, controller: new AbortController(), ids: new Set(),
		entries: [], cursor: null, loaded: false, loading: false, error: "" };
	listings[kind] = page;
	list?.replaceChildren();
	list?.dispatchEvent(new CustomEvent("listing-change", { bubbles: true, detail: { page, reset: kind } }));
	setCount(`${kind}-count`, "—");
	return loadCatalogPage(kind, restoreFocus);
}

function loadFolder(folderId) {
	currentFolderId = folderId;
	closeItemMenu();
	renderBreadcrumbs();
	return Promise.all([reloadListing("folder", folderId), reloadListing("file", folderId)]);
}

function openFolder(folder) {
	void navigateTo(`/folders/${folder.id}`);
}

function goToCrumb(index) {
	const folder = folderPath[index - 1];
	void navigateTo(folder ? `/folders/${folder.id}` : "/files");
}

function renderBreadcrumbs() {
	const nav = document.getElementById("breadcrumbs");
	if (!nav) { return; }

	const parts = [{ id: null, name: driveTitle }, ...folderPath];
	const heading = document.getElementById("directory-heading");
	if (heading) { heading.textContent = heading.title = parts.at(-1).name; }
	nav.innerHTML = "";
	parts.forEach((part, index) => {
		if (index > 0) {
			const sep = document.createElement("span");
			sep.className = "crumb-sep";
			sep.setAttribute("aria-hidden", "true");
			sep.textContent = "/";
			nav.appendChild(sep);
		}

		const current = index === parts.length - 1;
		const btn = document.createElement(current ? "span" : "button");
		btn.className = "crumb" + (current ? " crumb-current" : "");
		btn.textContent = btn.title = part.name;
		if (current) { btn.setAttribute("aria-current", "page"); }
		else {
			btn.type = "button";
			btn.dataset.dropFolder = part.id ?? "";
			btn.dataset.dropName = part.name;
			btn.addEventListener("click", () => goToCrumb(index));
		}
		nav.appendChild(btn);
	});
}

function setCount(id, count) {
	const el = document.getElementById(id);
	if (el) { el.textContent = String(count); }
}

const cardEntries = new WeakMap();
const selectedEntries = new Map();
let selectionMode = false;
let thumbnailObserver;

function renderCards(kind, items, list, entries = listings[kind].entries) {
	if (!list || !items.length) { return; }
	const folder = kind === "folder";
	const cards = document.createDocumentFragment();
	for (const item of items) {
		const visual = folder ? { icon: "folder-closed", cls: "icon-folder", label: "Folder" } : fileVisual(item);
		const previewable = !folder && isPreviewable(item);
		const card = document.createElement("div");
		card.className = folder ? "file-card folder-card folder-row" : "file-card file-row";
		card.classList.toggle("file-card-preview", previewable);
		card.draggable = baseView === "files";
		card.dataset.moveKind = kind;
		card.dataset.id = item.id;
		if (folder) {
			card.dataset.dropFolder = item.id;
			card.dataset.dropName = item.name;
		}
		const date = formatDate(item.created_at);
		const size = folder ? null : fileSize(item);
		card.innerHTML = `
			<span class="file-icon ${visual.cls}">${iconMarkup(visual.icon)}</span>
			<div class="file-card-body">
				<button class="file-name card-open" type="button" aria-keyshortcuts="Shift+F10 ContextMenu"></button>
				<div class="file-meta">
					<span class="file-type">${visual.label}</span>
					${size ? `<span class="file-size">${size.text}</span>` : ""}
					<span class="file-date">${date}</span>
					${size?.exact ? `<details class="file-size-details"><summary>Exact bytes</summary><span class="file-size-exact">${size.exact}</span></details>` : ""}
				</div>
			</div>
			<button class="icon-btn file-card-actions" type="button" data-action="menu" title="More actions"
				aria-haspopup="menu" aria-controls="file-menu" aria-expanded="false" aria-keyshortcuts="Shift+F10 ContextMenu">${iconMarkup("ellipsis")}</button>
			<span class="card-selection-mark" aria-hidden="true">${iconMarkup("check")}</span>`;
		const name = card.querySelector(".file-name");
		const dot = item.name.lastIndexOf(".");
		if (!folder && dot > 0 && item.name.length - dot > 1 && item.name.length - dot <= 13) {
			const stem = document.createElement("span");
			const extension = document.createElement("span");
			stem.className = "file-basename";
			extension.className = "file-extension";
			stem.textContent = item.name.slice(0, dot);
			extension.textContent = item.name.slice(dot);
			name.append(stem, extension);
			name.setAttribute("aria-label", item.name);
		} else { name.textContent = item.name; }
		name.title = item.name;
		card.querySelector("summary")?.setAttribute("aria-label", `Exact bytes for ${item.name}`);
		if (previewable) { name.setAttribute("aria-label", `Preview ${item.name}`); }
		card.querySelector("[data-action='menu']").setAttribute("aria-label", `Actions for ${item.name}`);
		const key = moveKey(kind, item.id);
		const entry = { kind, key, item, card, control: name };
		name.setAttribute("aria-pressed", "false");
		showStarIndicator(entry);
		entries.push(entry);
		cardEntries.set(card, entry);
		cards.appendChild(card);
		if (kind === "file") { thumbnailObserver?.watch(card, item); }
	}
	list.appendChild(cards);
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

class PreviewDisplayError extends Error {}

function checkPreviewSize(file, cap) {
    if (!Number.isSafeInteger(file.size) || file.size<1 || file.size>cap) {
        throw new PreviewDisplayError("This file is too large to preview. Use Download instead.");
    }
}

function extraPreviewKind(file) {
	return typeof PreviewMedia === "undefined" ? null : PreviewMedia.kind(file);
}

function isPreviewable(file) {
	const mime = String((file && file.mime) || "").toLowerCase();
	return !!extraPreviewKind(file) || mime === "application/pdf" || (typeof PreviewImage !== "undefined" && PreviewImage.supports(mime));
}

async function getPDFJS(signal) {
	let lib;
	try {
		lib = await import("/static/vendor/pdfjs/pdf.min.mjs");
	} catch {
		throw new PreviewDisplayError("PDF viewer is not available. Reload the page and try again.");
	}
	checkAbort(signal);
	lib.GlobalWorkerOptions.workerSrc = "/static/js/preview-pdf-worker.mjs";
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

// The route, dialog and content callbacks share one owner from metadata
// through close. A retiring PDF owns only its worker slot, never the dialog.
const preview = { active: null, generation: 0, retiring: null, bound: false };

function currentPreview(view) {
	if (!view || preview.active !== view) { return false; }
	if (session.read()?.epoch !== view.epoch || !getToken()) {
		closePreview();
		return false;
	}
	return true;
}

function canUsePreview(view) {
	return currentPreview(view) && !view.controller.signal.aborted;
}

function beginPreview(id, trigger) {
	thumbnailObserver?.suspend();
	const switching = !!preview.active;
	const focus = preview.active?.trigger || trigger || null;
	const scrollTop = preview.active?.scrollTop ?? document.getElementById("drop-zone")?.scrollTop;
	if (switching) { closePreview(true); }
	const view = {
		generation: ++preview.generation, epoch: session.read()?.epoch, id,
		file: null, sha256: null, controller: new AbortController(),
		adapter: null, gallery: null, trigger: focus, scrollTop, state: switching ? "switching" : "opening",
	};
	preview.active = view;
	const modal = document.getElementById("preview-modal");
	document.getElementById("preview-spinner").hidden = false;
	document.getElementById("preview-download").hidden = true;
	document.getElementById("pdf-download").hidden = true;
	for (const id of ["pdf-search-toggle", "pdf-sidebar-toggle"]) {
		const button = document.getElementById(id);
		if (button) { button.hidden = true; }
	}
	showDialog(modal);
	document.getElementById("preview-close").focus({ preventScroll: true });
	return view;
}

// PDF.js 6 owns both document and worker through the loading task. A timeout
// ends the *wait*, never grants a second slot. Unconfirmed teardown fails closed.
async function destroyPDFTask(task) {
	const slot = new AbortController();
	preview.retiring = slot;
	try {
		await task.destroy();
		preview.retiring = null;
	} catch {
		// Keep the failed slot until reload.
	} finally {
		slot.abort();
	}
}

function waitForPDFRelease(signal) {
	const slot = preview.retiring;
	return new Promise((resolve, reject) => {
		const finish = () => {
			clearTimeout(timer);
			slot.signal.removeEventListener("abort", finish);
			signal.removeEventListener("abort", finish);
			if (signal.aborted) { reject(abortError()); }
			else if (preview.retiring) { reject(new PreviewDisplayError("Could not finish closing the previous PDF. Retry or reload the page.")); }
			else { resolve(); }
		};
		const timer = setTimeout(finish, 5000);
		slot.signal.addEventListener("abort", finish);
		signal.addEventListener("abort", finish);
		if (slot.signal.aborted || signal.aborted) { finish(); }
	});
}

function releasePreviewResources(view) {
	const adapter = view.adapter;
	view.adapter = null;
	view.controller.abort();
	if (!adapter) { return; }
	if (adapter.kind === "image") {
		const { img, url } = adapter;
		img.onload = img.onerror = null;
		img.hidden = true;
		img.removeAttribute("src");
		img.alt = "";
		img.replaceWith(img.cloneNode(false));
		if (url) { URL.revokeObjectURL(url); }
	} else if (adapter.kind === "pdf") {
		const { pdfLoadingTask } = adapter;
		adapter.pdfLoadingTask = null;
		if (pdfLoadingTask) { void destroyPDFTask(pdfLoadingTask); }
		document.getElementById("preview-pdf-wrap").hidden = true;
		for (const id of ["pdf-search-toggle", "pdf-sidebar-toggle"]) {
			const button = document.getElementById(id);
			if (button) { button.hidden = true; }
		}
		updatePDFControls();
	}
}

function failPreview(view, error) {
	if (!canUsePreview(view)) { return; }
	if (error?.status === 401) { closePreview(); return; }
	view.state = "error";
	imageControls?.ready(false);
	if (document.activeElement?.closest("#preview-pdf-wrap, #pdf-challenge")) {
		document.getElementById("preview-close").focus({ preventScroll: true });
	}
	releasePreviewResources(view);
	// Do not expose parser diagnostics, internal URLs or stack traces.
	const known = error instanceof PreviewDisplayError || error instanceof PreviewTransportError ||
		(typeof PreviewImage !== "undefined" && error instanceof PreviewImage.Failure);
	const fallback = error?.name === "InvalidPDFException" || error?.message === "invalid PDF"
		? "This is an invalid PDF." : "This file could not be displayed.";
	showPreviewError(known ? error.message : fallback);
}

function closePreview(switching = false) {
	const view = preview.active;
	if (!view) { return; }
	preview.active = null;
	view.state = "closing";
	imageControls?.clear();
	view.gallery = null;
	releasePreviewResources(view);
	const modal = document.getElementById("preview-modal");
	modal.removeAttribute("data-viewer");
	const info = document.getElementById("preview-info");
	info.hidden = true;
	info.setAttribute("aria-expanded", "false");
	document.getElementById("preview-panel").hidden = true;
	document.getElementById("preview-full-name").textContent = "";
	document.getElementById("preview-facts").textContent = "";
	for (const id of ["preview-error", "preview-meta", "preview-details"]) {
		const el = document.getElementById(id);
		el.hidden = true;
		el.textContent = el.title = "";
	}
	const name = document.getElementById("preview-file-name");
	name.textContent = name.title = "";
	document.getElementById("preview-title").textContent = "Preview";
	document.getElementById("preview-spinner").hidden = true;
	if (!switching) {
		// Firefox may complete native focus scrolling after dialog.close().
		const workspace = document.getElementById("drop-zone");
		if (workspace && modal.open) {
			modal.addEventListener("close", () => {
				if (!preview.active && preview.generation === view.generation) { workspace.scrollTop = view.scrollTop; }
			}, { once: true });
		}
		hideDialog(modal, view.trigger);
		thumbnailObserver?.resume();
	}
	view.trigger = view.file = view.sha256 = null;
	view.state = "closed";
}

function renderPDFPage(view) {
	return view.adapter.render();
}

function updatePDFControls(pdf) {
	const { doc, pageNumber, scale = 1 } = pdf || {};
	const pageInfo = document.getElementById("pdf-page-info");
	const zoomInfo = document.getElementById("pdf-zoom-info");
	const prev = document.getElementById("pdf-prev");
	const next = document.getElementById("pdf-next");
	const total = doc ? doc.numPages : 0;
	const focused = document.activeElement;
	if (pageInfo) {
		pageInfo.textContent = `Page ${doc ? pageNumber : 0} of ${total}`;
	}
	if (zoomInfo) {
		const percent = Math.round(scale * 100);
		zoomInfo.textContent = percent ? String(percent) + "%" : "<1%";
	}
	if (prev) { prev.disabled = !doc || pageNumber <= 1; }
	if (next) { next.disabled = !doc || pageNumber >= total; }
	if (pdf?.sidebar) {
		const input = document.getElementById("pdf-page");
		if (input !== focused) {
			input.value = pageNumber;
			input.removeAttribute("aria-invalid");
		}
		document.getElementById("pdf-total").textContent = "/ " + total;
		document.getElementById("pdf-sidebar-count").textContent = pageNumber + " / " + total;
		for (const mode of ["page", "width"]) {
			document.getElementById("pdf-fit-" + mode).setAttribute("aria-pressed", String(mode === pdf.mode));
		}
	}
	// Keep focus inside the modal when navigation reaches a boundary.
	if (doc && (focused === prev || focused === next) && focused?.disabled) {
		document.getElementById("pdf-scroll").focus({ preventScroll: true });
	}
}

function createPDFTask(pdf, file, pdfjs, first, transport, fail) {
	const { signal } = pdf;
	class Ranges extends pdfjs.PDFDataRangeTransport {
		constructor() { super(file.size, first); this.queue = []; this.running = false; }
		requestDataRange(begin, end) {
			if (!pdf.current()) { return; }
			// A valid image/content stream can span most of this capped PDF.
			// Allocate only the active range; HTTP reads still stay at 64 KiB.
			if (!Number.isSafeInteger(begin) || !Number.isSafeInteger(end) ||
				begin < 0 || end <= begin || end > file.size || end - begin > PDF_PREVIEW_BYTES) {
				fail(new PreviewDisplayError("PDF requested an excessive range"));
				return;
			}
			// PDF.js coalesces overlapping chunk reads internally. Each reader
			// callback must receive its own transferable backing store.
			if (this.queue.length >= 16) {
				fail(new PreviewDisplayError("PDF requested an excessive range"));
				return;
			}
			// Charge a cover before allocating a coalesced PDF.js range.
			if (pdf.coverBytesLeft !== undefined) {
				pdf.coverBytesLeft -= end - begin;
				if (pdf.coverBytesLeft < 0) { fail(new PreviewDisplayError("Cover read limit reached.")); return; }
			}
			this.queue.push([begin, end]);
			void this.pump();
		}
		async pump() {
			if (this.running) { return; }
			this.running = true;
			try {
				while (this.queue.length && pdf.current()) {
					const [begin, end] = this.queue.shift();
					// A single HTTP chunk can go straight to PDF.js.
					let combined = end - begin > PDF_RANGE_BYTES ? new Uint8Array(end - begin) : null;
					for (let pos = begin; pos < end; pos += PDF_RANGE_BYTES) {
						const stop = Math.min(end, pos + PDF_RANGE_BYTES);
						const target = combined?.subarray(pos - begin, stop - begin);
						const bytes = await transport.range(pos, stop, target);
						if (!pdf.current()) { return; }
						combined ??= bytes;
					}
					// PDF.js 6 completes its range reader on one onDataRange.
					this.onDataRange(begin, combined);
				}
			} catch (error) {
				fail(error);
			} finally { this.running = false; }
		}
		abort() { this.queue = []; }
	}
	const ranges = new Ranges();
	signal.addEventListener("abort", () => ranges.abort(), { once: true });

	return pdfjs.getDocument({
		range: ranges, length: file.size, rangeChunkSize: PDF_RANGE_BYTES,
		CanvasFactory: PDFViewer.canvasFactory(pdf),
		enableXfa: false, isOffscreenCanvasSupported: false, disableWorkerRendering: true,
		canvasMaxAreaInBytes: 6 * 1024 * 1024 * 4,
		maxImageSize: pdf.coverBytesLeft === undefined ? -1 : 6 * 1024 * 1024,
		disableAutoFetch: true, disableStream: true,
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
}

async function loadPDF(view, transport) {
	const { file } = view;
	const { signal } = view.controller;
	const pdf = view.adapter = new PDFViewer.Viewer(view);
	pdf.bindChallenge();
	updatePDFControls();
	const pdfjs = await awaitAbortable(getPDFJS(signal), signal);
	if (!canUsePreview(view)) { return; }
	const first = await transport.range(0, Math.min(file.size, PDF_RANGE_BYTES));
	if (!canUsePreview(view)) { return; }
	const wrap = document.getElementById("preview-pdf-wrap");
	// Unhide before measuring: the scroll container has no width while hidden.
	const scroll = document.getElementById("pdf-scroll");
	if (wrap) { wrap.hidden = false; }
	if (scroll) {
		scroll.tabIndex = -1;
		scroll.scrollTop = scroll.scrollLeft = 0;
	}

	pdf.pdfLoadingTask = createPDFTask(pdf, file, pdfjs, first, transport, error => failPreview(view, error));
	pdf.pdfLoadingTask.onPassword = (callback, reason) => {
		if (canUsePreview(view)) { pdf.challenge(callback, reason === pdfjs.PasswordResponses.INCORRECT_PASSWORD); }
	};
	const doc = await awaitAbortable(pdf.pdfLoadingTask.promise, signal);
	if (!canUsePreview(view)) { return; }
	pdf.doc = doc;
	pdf.start();
	await renderPDFPage(view);
	if (!canUsePreview(view)) { return; }
	updatePDFControls(pdf);
	if (scroll) { scroll.tabIndex = 0; }
	document.getElementById("preview-spinner").hidden = true;
	view.state = "ready";
	updatePreviewSummary(view);
}

function goToPDFPage(delta) {
	const view = preview.active;
	if (canUsePreview(view) && view.state === "ready" && view.adapter.kind === "pdf") {
		return view.adapter.go(view.adapter.pageNumber + delta);
	}
}

function changePDFZoom(factor) {
	const view = preview.active;
	if (canUsePreview(view) && view.state === "ready" && view.adapter.kind === "pdf") {
		return view.adapter.zoom(factor);
	}
}

// A narrow layout or a coarse primary pointer is a conservative policy
// signal, not a memory estimate. Never raise the cap in this document,
// including a reopen after rotation or a BFCache restoration.
const constrainedLayout = window.matchMedia?.("(max-width: 760px), (pointer: coarse)");
let constrainedImages = !!constrainedLayout?.matches;

function imageBudgetConstrained() {
	constrainedImages ||= !!constrainedLayout?.matches;
	return constrainedImages;
}

constrainedLayout?.addEventListener("change", event => {
	if (!event.matches) { return; }
	constrainedImages = true;
	const view = preview.active;
	if (view?.adapter?.kind === "pdf" && canUsePreview(view)) { view.adapter.constrain(); }
	if (view?.adapter?.kind !== "image" || !view.adapter.info || !canUsePreview(view)) { return; }
	const { info } = view.adapter;
	try {
		PreviewImage.dimensions(info.width, info.height, true);
	} catch (error) {
		failPreview(view, error);
	}
});

async function loadPreviewImage(view, mime, transport) {
	const img = document.getElementById("preview-image");
	const image = view.adapter = { kind: "image", img, url: null };
	const bytes = await transport.full();
	if (!canUsePreview(view)) { return; }
	const info = PreviewImage.inspect(bytes, mime, imageBudgetConstrained());
	// Layout may already match a lower cap before its change event arrives.
	if (!canUsePreview(view)) { return; }
	PreviewImage.dimensions(info.width, info.height, imageBudgetConstrained());
	image.info = info;
	const url = URL.createObjectURL(new Blob([bytes], { type: mime }));
	if (!canUsePreview(view)) {
		URL.revokeObjectURL(url);
		return;
	}
	image.url = url;
	bindPreviewImage(view);
}

// Keep the transport buffer out of the image event handlers' scope.
function bindPreviewImage(view) {
	const { img, info, url } = view.adapter;
	img.onerror = () => failPreview(view, new PreviewDisplayError("This image is invalid or incomplete."));
	img.onload = () => {
		if (!canUsePreview(view)) { return; }
		try {
			PreviewImage.verifyDecoded(info, img.naturalWidth, img.naturalHeight, imageBudgetConstrained());
		} catch (error) {
			failPreview(view, error);
			return;
		}
		img.onload = img.onerror = null;
		document.getElementById("preview-spinner").hidden = true;
		img.hidden = false;
		if (imageControls) {
			view.adapter.viewer = ImageViewer.mount(img, view.controller.signal);
			imageControls.ready(true);
		}
		view.state = "ready";
		updatePreviewSummary(view);
	};
	img.alt = view.file.name;
	PreviewImage.dimensions(info.width, info.height, imageBudgetConstrained());
	img.src = url;
}

// The dialog owns no content resources. Read only the current adapter's
// already decoded dimensions/page count, including when a panel opens early.
function updatePreviewSummary(view) {
	const { file, adapter } = view;
	const size = fileSize(file);
	const extra = [];
	let summary;
	if (view.state === "ready" && adapter.kind === "image") {
		summary = `${adapter.img.naturalWidth} × ${adapter.img.naturalHeight}`;
		extra.push(["Dimensions", summary + " px"]);
	} else if (view.state === "ready" && adapter.kind === "pdf") {
		const pages = adapter.doc.numPages;
		summary = `${pages} ${pages === 1 ? "page" : "pages"}`;
		extra.push(["Pages", pages]);
	}
	const meta = document.getElementById("preview-meta");
	meta.hidden = false;
	meta.textContent = [summary, size.text].filter(Boolean).join(" · ");
	meta.title = [size.exact, file.mime, formatDate(file.created_at)].filter(Boolean).join(" · ");

	if (!document.getElementById("preview-panel").hidden) {
		const location = view.gallery ? view.gallery.candidates[view.gallery.index].location : view.trigger?.dataset.fileLocation;
		renderFileInformation(document.getElementById("preview-facts"), file, location, extra);
	}
}

function togglePreviewInfo() {
	const view = preview.active;
	if (!currentPreview(view) || !view.file || view.adapter?.kind === "information") { return; }
	const panel = document.getElementById("preview-panel");
	const toggle = document.getElementById("preview-info");
	panel.hidden = !panel.hidden;
	toggle.setAttribute("aria-expanded", String(!panel.hidden));
	if (!panel.hidden) {
		document.getElementById("preview-full-name").textContent = view.file.name;
		updatePreviewSummary(view);
		panel.scrollTop = 0;
		panel.focus({ preventScroll: true });
	}
}

async function openPreview(file, trigger, view = beginPreview(file.id, trigger)) {
	if (!canUsePreview(view) || view.file) { return; }
	if (file.id !== view.id) { failPreview(view, new PreviewDisplayError("File metadata does not match the preview.")); return; }
	file = Object.freeze({ ...file });
	view.file = file;
	view.sha256 = file.sha256 || null;
	view.trigger ||= trigger;
	const previewable = isPreviewable(file);
	const mime = String(file.mime || "").toLowerCase();
	const isPDF = mime === "application/pdf";
	const nameEl = document.getElementById("preview-file-name");
	if (nameEl) { nameEl.textContent = nameEl.title = file.name; }
	document.getElementById("preview-spinner").hidden = !previewable;
	document.getElementById("preview-download").hidden = isPDF;
	document.getElementById("pdf-download").hidden = !isPDF;
	const kind = !previewable ? "information" : isPDF ? "pdf" : extraPreviewKind(file) || "image";
	if (kind !== "image" && view.gallery) {
		// Metadata may have changed since the catalog snapshot.
		failPreview(view, new PreviewDisplayError("This image is no longer available for preview."));
		return;
	}
	document.getElementById("preview-modal").setAttribute("data-viewer", kind);
	document.getElementById("preview-title").textContent = !previewable ? "File information" : isPDF ? "PDF Preview" :
		kind[0].toUpperCase() + kind.slice(1) + " Preview";
	document.getElementById("preview-info").hidden = !previewable;
	if (kind === "image") { imageControls?.show(); }
	const details = document.getElementById("preview-details");
	details.hidden = previewable;
	updatePreviewSummary(view);
	if (!previewable) {
		renderFileInformation(details, file, trigger?.dataset.fileLocation, [["Name", file.name]]);
		view.adapter = { kind: "information" };
		view.state = "unsupported";
		return;
	}
	view.state = "loading";
	try {
		if (kind === "image" && file.size === 0) { throw new PreviewImage.Failure("invalid"); }
		if (isPDF || kind === "image") { checkPreviewSize(file, isPDF ? PDF_PREVIEW_BYTES : IMAGE_PREVIEW_BYTES); }
		if (preview.retiring) { await waitForPDFRelease(view.controller.signal); }
		if (!canUsePreview(view)) { return; }
		if (kind === "text") { await PreviewMedia.openText(view); return; }
		if (kind === "audio" || kind === "video") { await PreviewMedia.openPlayer(view, kind); return; }
		const transport = createPreviewTransport({
			file, epoch: view.epoch, signal: view.controller.signal,
			current: () => preview.active === view,
			limit: isPDF ? PDF_PREVIEW_BYTES : IMAGE_PREVIEW_BYTES,
		});
		if (isPDF) { await loadPDF(view, transport); }
		else { await loadPreviewImage(view, mime, transport); }
	} catch (error) {
		failPreview(view, error);
	}
}

let imageControls;

function showGallery(view) {
	document.getElementById("preview-modal").setAttribute("data-viewer", "image");
	document.getElementById("preview-title").textContent = "Image Preview";
	imageControls.gallery(view.gallery);
}

function bindPreview() {
	const modal = document.getElementById("preview-modal");
	if (!modal || preview.bound) { return; }
	preview.bound = true;
	document.getElementById("preview-info").addEventListener("click", togglePreviewInfo);
	document.getElementById("preview-close").addEventListener("click", dismissPreview);
	for (const id of ["preview-download", "pdf-download"]) {
		document.getElementById(id).addEventListener("click", () => {
			const view = preview.active;
			if (currentPreview(view) && view.file) { void downloadFile(view.file); }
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

	imageControls = ImageViewer.bind(modal, {
		active: () => currentPreview(preview.active) ? preview.active : null,
		navigate: changeGalleryImage,
		info: togglePreviewInfo,
	});
	bindDialog(modal, () => {
		if (!imageControls.exitFullscreen()) { dismissPreview(); }
	});
}

async function readProfile() {
	const res = await api("/api/v1/me", { signal: AbortSignal.timeout(15000) }).catch(() => null);
	return res?.ok ? res.data : null;
}

let profileRequest = 0;

async function loadProfile() {
	const request = ++profileRequest;
	const profile = await readProfile();
	if (request !== profileRequest) { return; }
	const adminLink = document.getElementById("admin-link");
	if (adminLink) { adminLink.hidden = profile?.role !== "admin"; }
	document.getElementById("profile-role").textContent = profile?.role === "admin" ? "Administrator" : "Account";
	const email = profile?.email || "";
	if (email) {
		const emailEl = document.getElementById("profile-email");
		const fullEmail = document.getElementById("profile-email-full");
		if (emailEl.textContent !== email) {
			emailEl.textContent = emailEl.title = fullEmail.textContent = email;
			document.getElementById("profile-initial").textContent = email.charAt(0).toUpperCase();
		}
		document.getElementById("profile-details").hidden = false;
	}
	renderStorageUsage(profile);
	renderStorageUsage(profile, "home-storage");
	return profile;
}

function profileStorage(profile) {
	const { byteCount, formatBytes } = StorageMetrics;
	const unlimited = profile?.quota_unlimited === true;
	const used = byteCount(profile?.used_bytes_exact ?? profile?.used_bytes);
	const quota = unlimited ? null : byteCount(profile?.quota_bytes_exact ?? profile?.quota_bytes);
	return { used, quota, unlimited, usage: formatBytes(used), limit: formatBytes(quota, unlimited) };
}

function renderStorageUsage(profile, prefix = "storage") {
	const { rounded } = StorageMetrics;
	const { used, quota, unlimited, usage, limit } = profileStorage(profile);
	const detail = document.getElementById(`${prefix}-detail`);
	detail.textContent = !profile ? "Storage usage unavailable." : quota > 0n ? `${usage.text} used of ${limit.text}` : `${usage.text} used`;
	const quotaLabel = document.getElementById(`${prefix}-quota`);
	quotaLabel.hidden = !profile || quota > 0n;
	quotaLabel.textContent = unlimited ? "No storage limit" : `${limit.text} quota`;

	const storageText = document.getElementById(`${prefix}-text`);
	const fill = document.getElementById(`${prefix}-fill`);
	const bar = fill.parentElement;
	bar.hidden = storageText.hidden = used === null || quota === null || quota === 0n;
	if (bar.hidden) {
		bar.removeAttribute("aria-valuenow");
		bar.removeAttribute("aria-valuetext");
		return;
	}
	const bounded = used < quota ? used : quota;
	const percent = rounded(bounded * 100n, quota);
	const label = bounded > 0n && bounded * 100n < quota ? "<1%" : `${percent}%`;
	storageText.textContent = label;
	bar.setAttribute("aria-valuenow", String(percent));
	bar.setAttribute("aria-valuetext", label);
	fill.style.width = `${Number(rounded(bounded * 1000n, quota)) / 10}%`;
	const warn = used * 100n >= quota * 80n;
	const danger = used * 100n >= quota * 95n;
	fill.classList.toggle("is-warn", warn && !danger);
	fill.classList.toggle("is-danger", danger);
}

/* ---------------- file menu & sharing ---------------- */

function openItemMenu(button, { item, kind, key }, { trigger = button, point } = {}) {
	const menu = document.getElementById("file-menu");
	if (!point && menuSelection?.button === button) {
		closeItemMenu(true);
		return;
	}
	closeItemMenu();

	const batch = selectedEntries.size > 1 && selectedEntries.has(key);
	const policy = batchPolicy(batch ? [...selectedEntries.values()] : [{ kind, item }]);
	const restricted = !policy.move;
	menu.querySelector('[data-menu-action="copy"]').hidden = !policy.copy;
	if (restricted && selectedEntries.size > starLimit) { showStatus("Select up to 100 items at a time.", true); return; }
	menuSelection = { item, kind, key, button, trigger, point, batch };
	updateStarActions(menu, batch ? selectedStarTargets() : [{ item }]);
	for (const action of ["move", "delete"]) { menu.querySelector(`[data-menu-action="${action}"]`).hidden = restricted; }
	menu.querySelector(".context-menu-sep:last-of-type").hidden = restricted;
	menu.querySelectorAll("[data-file-only]").forEach((el) => { el.hidden = batch || kind !== "file"; });
	menu.querySelector('[data-menu-action="open-folder"]').hidden = batch || kind !== "folder";
	menu.querySelector('[data-menu-action="preview"]').hidden = batch || kind !== "file" || !isPreviewable(item);
	menu.querySelector('[data-menu-action="rename"]').hidden = batch;
	menu.querySelector(".context-menu-sep").hidden = batch;
	menu.querySelector('[data-menu-action="move"] [data-menu-label]').textContent = batch ? "Move selected" : "Move";
	menu.querySelector('[data-menu-action="delete"] [data-menu-label]').textContent = batch ? "Move selected to Trash" : "Move to Trash";
	button.setAttribute("aria-expanded", "true");

	menu.hidden = false;
	menu.inert = false;
	menu.removeAttribute("aria-hidden");
	menu.scrollTop = 0;
	positionItemMenu();

	const firstItem = menu.querySelector(".context-menu-item:not([hidden])");
	firstItem?.focus({ preventScroll: true });
}

function positionItemMenu() {
	if (!menuSelection) { return; }
	const { button, point } = menuSelection;
	const menu = document.getElementById("file-menu");
	const rect = button.getBoundingClientRect();
	const anchor = point ? button.closest(".file-card")?.getBoundingClientRect() ?? rect : rect;
	const workspace = document.getElementById("drop-zone").getBoundingClientRect();
	const pointerLeftCard = point && (point.x < anchor.left || point.x > anchor.right ||
		point.y < Math.max(anchor.top, workspace.top) || point.y > Math.min(anchor.bottom, workspace.bottom));
	if (!button.isConnected || !anchor.height || anchor.bottom <= workspace.top || anchor.top >= workspace.bottom || pointerLeftCard) {
		closeItemMenu(true);
		return;
	}

	const edge = 8;
	const gap = 6;
	const viewport = window.visualViewport;
	const start = viewport?.offsetLeft ?? 0;
	const top = viewport?.offsetTop ?? 0;
	const viewportWidth = viewport?.width ?? window.innerWidth;
	const viewportHeight = viewport?.height ?? window.innerHeight;
	const lowerAnchor = point?.y ?? rect.bottom + gap;
	const upperAnchor = point?.y ?? rect.top - gap;
	const below = top + viewportHeight - edge - lowerAnchor;
	const above = upperAnchor - top - edge;
	menu.style.maxWidth = `${viewportWidth - 2 * edge}px`;
	menu.style.maxHeight = `${Math.max(0, above, below)}px`;
	const width = menu.offsetWidth;
	const height = menu.offsetHeight;
	const right = start + viewportWidth - edge - width;
	let left = point?.x ?? rect.right - width;
	if (point && left > right) { left -= width; }
	const y = height > below && above > below ? upperAnchor - height : lowerAnchor;
	menu.style.left = `${Math.max(start + edge, Math.min(left, right))}px`;
	menu.style.top = `${Math.max(top + edge, Math.min(y, top + viewportHeight - edge - height))}px`;
}

function closeItemMenu(restoreFocus = false) {
	if (!menuSelection) { return; }
	const { button, trigger } = menuSelection;
	menuSelection = null;
	const menu = document.getElementById("file-menu");
	menu.inert = true;
	menu.hidden = true;
	menu.setAttribute("aria-hidden", "true");
	button.setAttribute("aria-expanded", "false");
	if (restoreFocus) { focusCurrentView(trigger); }
}

const fileFormatNames = new Map([
	["application/pdf", "PDF document"],
	["image/jpeg", "JPEG image"], ["image/png", "PNG image"], ["image/gif", "GIF image"],
	["image/webp", "WebP image"], ["image/avif", "AVIF image"], ["image/svg+xml", "SVG image"],
	["image/bmp", "Bitmap image"], ["image/tiff", "TIFF image"], ["image/heic", "HEIC image"],
	["text/plain", "Plain text"], ["text/markdown", "Markdown document"], ["text/html", "HTML document"],
	["text/csv", "CSV spreadsheet"], ["application/json", "JSON document"],
	["application/zip", "ZIP archive"], ["application/gzip", "Gzip archive"],
	["application/x-7z-compressed", "7-Zip archive"], ["application/vnd.rar", "RAR archive"],
	["application/msword", "Word document"], ["application/vnd.openxmlformats-officedocument.wordprocessingml.document", "Word document"],
	["application/vnd.ms-excel", "Excel spreadsheet"], ["application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", "Excel spreadsheet"],
	["application/vnd.ms-powerpoint", "PowerPoint presentation"], ["application/vnd.openxmlformats-officedocument.presentationml.presentation", "PowerPoint presentation"],
	["audio/mpeg", "MP3 audio"], ["audio/wav", "WAV audio"], ["audio/flac", "FLAC audio"],
	["video/mp4", "MP4 video"], ["video/webm", "WebM video"], ["video/quicktime", "QuickTime video"],
]);

function renderFileInformation(list, file, location, extra = []) {
	const mime = (file.mime || "").split(";", 1)[0].trim().toLowerCase();
	if (!location) {
		if (file.folder_id === null) { location = driveTitle; }
		else if (folderPath.at(-1)?.id === file.folder_id && folderPath.length) {
			location = [driveTitle, ...folderPath.map(folder => folder.name)].join(" / ");
		}
	}
	const facts = [
		["Type", fileFormatNames.get(mime) ?? fileVisual(file).label],
		["Size", fileSize(file).text],
		...extra,
		["Location", location],
		["Created", formatDate(file.created_at)],
	];
	const rows = document.createDocumentFragment();
	for (const [label, value] of facts) {
		if (!value) { continue; }
		const row = document.createElement("div");
		const term = document.createElement("dt");
		const detail = document.createElement("dd");
		term.textContent = label;
		detail.textContent = value;
		row.append(term, detail);
		rows.append(row);
	}
	list.replaceChildren(rows);
}

function openFileDetails(file, trigger) {
	const dialog = document.getElementById("file-details-dialog");
	document.getElementById("file-details-name").textContent = file.name;
	renderFileInformation(document.getElementById("file-details-facts"), file);
	fileDetailsTrigger = trigger;
	showDialog(dialog);
}

function closeFileDetails() {
	const dialog = document.getElementById("file-details-dialog");
	if (!dialog.open) { return; }
	hideDialog(dialog, fileDetailsTrigger);
	fileDetailsTrigger = null;
}

function openShareModal(file, url, expiresAt, trigger) {
	const modal = document.getElementById("share-modal");
	if (!modal) { return; }

	shareTrigger = trigger;
	const name = document.getElementById("share-file-name");
	name.textContent = name.title = file.name;
	const input = document.getElementById("share-link");
	input.value = url;
	document.getElementById("share-expires").replaceChildren(catalogTime("Expires", expiresAt));
	const open = document.getElementById("share-open");
	open.hidden = true;
	try {
		const publicURL = new URL(url);
		if (publicURL.protocol === "https:" || publicURL.protocol === "http:") {
			open.href = publicURL.href;
			open.hidden = false;
		}
	} catch { /* The readonly field remains available. */ }
	document.getElementById("share-copy").classList.remove("is-copied");
	document.getElementById("share-feedback").textContent = "";
	showDialog(modal);
	input.focus();
	input.select();
}

function closeShareModal() {
	const modal = document.getElementById("share-modal");
	if (!modal?.open) { return; }
	hideDialog(modal, shareTrigger);
	shareTrigger = null;
	document.getElementById("share-link").value = "";
	document.getElementById("share-open").removeAttribute("href");
}

async function copyShareLink() {
	const input = document.getElementById("share-link");
	const link = input.value;
	let copied = false;
	try {
		if (navigator.clipboard && window.isSecureContext) {
			await navigator.clipboard.writeText(link);
			copied = true;
		}
	} catch {
		// Clipboard API may be blocked (permissions, headless browser, etc.).
		// Fall back to the legacy selection-based copy below.
	}

	if (input.value !== link) { return; }
	if (!copied) {
		try {
			input.focus();
			input.select();
			copied = document.execCommand("copy");
		} catch {
			copied = false;
		}
	}

	document.getElementById("share-copy").classList.toggle("is-copied", copied);
	document.getElementById("share-feedback").textContent = copied ? "Link copied." : "Could not copy the link. Copy it from the field above.";
}

// Keep the menu flag separate from the dialog's batch of item snapshots.
function runItemAction(action, { batch, ...selection }) {
	if (action === "star" || action === "unstar") {
		const entries = batch ? selectedStarTargets() : [loadedEntry(selection.key)];
		if (entries.every(Boolean)) { void changeStars(action, entries); }
	} else if (action === "preview") { void navigateTo(`/files/${selection.item.id}`, { trigger: selection.trigger }); }
	else if (action === "open-folder") { openFolder(selection.item); }
	else if (action === "download") { void downloadEntries(batch ? [...selectedEntries.values()] : [selection]); }
	else if (action === "versions" || action === "replace") { void openVersions(selection, action); }
	else if (action === "details") { openFileDetails(selection.item, selection.trigger); }
	else if (action === "copy") {
		openDirectoryBatch(action, selection.trigger, batch ? undefined : [selection]);
	} else if (batch && (action === "move" || action === "delete")) {
		openDirectoryBatch(action, selection.trigger);
	} else { openItemDialog(action, selection); }
}

function bindItemMenu() {
	const menu = document.getElementById("file-menu");
	const modal = document.getElementById("share-modal");
	if (!menu) { return; }

	menu.addEventListener("click", (e) => {
		const action = e.target.closest("[data-menu-action]:not([hidden])")?.dataset.menuAction;
		const selection = menuSelection;
		if (!action || !selection) { return; }
		closeItemMenu(true);
		runItemAction(action, selection);
	});

	menu.addEventListener("keydown", (e) => {
		if (e.key === "Escape" || e.key === "Tab") {
			if (e.key === "Escape") { e.preventDefault(); }
			closeItemMenu(true);
			return;
		}
		const items = [...menu.querySelectorAll(".context-menu-item:not([hidden])")];
		const index = items.indexOf(document.activeElement);
		if (e.key === "ArrowDown") {
			e.preventDefault();
			items[(index + 1) % items.length].focus();
		}
		if (e.key === "ArrowUp") {
			e.preventDefault();
			items[(index - 1 + items.length) % items.length].focus();
		}
		if (e.key === "Home" || e.key === "End") {
			e.preventDefault();
			(e.key === "Home" ? items[0] : items.at(-1))?.focus();
		}
	});

	const dismissOutside = (e) => {
		if (!menuSelection || e.defaultPrevented) { return; }
		const path = e.composedPath();
		if (!path.includes(menu) && (e.type === "contextmenu" || !path.includes(menuSelection.button))) {
			const active = document.activeElement;
			closeItemMenu(menu.contains(active) || active === document.body);
		}
	};
	document.addEventListener("click", dismissOutside);
	document.addEventListener("contextmenu", dismissOutside);
	window.addEventListener("resize", positionItemMenu);
	window.visualViewport?.addEventListener("resize", positionItemMenu);
	window.visualViewport?.addEventListener("scroll", positionItemMenu);
	window.addEventListener("scroll", (event) => {
		if (event.target !== menu) { positionItemMenu(); }
	}, true);
	bindDialog(document.getElementById("file-details-dialog"), closeFileDetails);
	document.getElementById("file-details-close").addEventListener("click", closeFileDetails);

	if (modal) {
		bindDialog(modal, closeShareModal);
		const closeBtn = document.getElementById("share-close");
		const doneBtn = document.getElementById("share-done");
		const copyBtn = document.getElementById("share-copy");
		if (closeBtn) { closeBtn.addEventListener("click", closeShareModal); }
		if (doneBtn) { doneBtn.addEventListener("click", closeShareModal); }
		if (copyBtn) { copyBtn.addEventListener("click", copyShareLink); }
	}
}

/* ---------------- rename, move and delete ---------------- */

let itemAction = null;
const itemActionLabel = { copy: "Copy", create: "Create", rename: "Rename", move: "Move", delete: "Move to Trash", restore: "Restore",
	share: "Create link", revoke: "Revoke" };
const itemActionIcon = { copy: "copy", create: "file", rename: "pencil", move: "folder-input", delete: "trash-2", restore: "folder-open",
	share: "link-2", revoke: "link-2" };

function openItemDialog(mode, selection) {
	const dialog = document.getElementById("item-dialog");
	dialog.dataset.action = mode;
	document.getElementById("item-dialog-icon").setAttribute("href", `/static/vendor/lucide.svg#${itemActionIcon[mode]}`);
	const source = explorer.view === "starred" ? selection.item.parent_id : currentFolderId;
	const action = { ...selection, mode, source, epoch: session.read()?.epoch, generation: explorer.generation, saving: false, destination: null,
		selected: selectedEntries.get(selection.key) };
	itemAction = action;
	document.getElementById("batch-progress").hidden = true;
	const input = document.getElementById("rename-name");
	input.value = mode === "rename" ? action.item.name : "";
	document.getElementById("item-title").textContent = mode === "create" ? "New file" : mode === "share" ? "Share file"
		: mode === "revoke" ? "Revoke public link"
		: mode === "delete" ? `Move ${action.batch ? action.batch.length + " items" : action.kind} to Trash?`
		: `${itemActionLabel[mode]} ${action.kind}`;
	if (action.batch?.length > 1 && mode !== "delete") {
		document.getElementById("item-title").textContent = `${itemActionLabel[mode]} ${action.batch.length} items`;
	}
	document.getElementById("item-name").textContent = action.item.name;
	document.getElementById("item-name").title = action.item.name;
	document.getElementById("rename-fields").hidden = mode !== "rename" && mode !== "create";
	document.getElementById("move-fields").hidden = mode !== "move";
	const description = document.getElementById("delete-description");
	description.hidden = mode !== "delete" && mode !== "revoke";
	description.textContent = action.batch ? "Move the selected items to Trash? Public links to these files and files in selected folders will stop working."
		: mode === "revoke" ? "Anyone using this link will lose access to the file."
		: action.kind === "folder"
		? "Move this folder and everything inside it to Trash? Public links to its files will stop working."
		: "Move this file to Trash? Its public links will stop working.";
	const hint = !description.hidden ? "delete-description"
		: ({ share: "share-create-hint", restore: "restore-description" })[mode];
	dialog.setAttribute("aria-describedby", hint ? `item-name ${hint}` : "item-name");
	const restore = document.getElementById("restore-description");
	restore.hidden = mode !== "restore";
	restore.textContent = action.batch ? "Restore files to their original locations or choose one destination. Existing files will be kept."
		: action.kind === "folder"
		? "Restore this folder and the items deleted with it to the original location."
		: "Restore this file to the original location.";
	document.getElementById("restore-location").hidden = mode !== "restore";
	document.getElementById("share-duration-fields").hidden = mode !== "share";
	document.getElementById("share-create-hint").hidden = mode !== "share";
	document.getElementById("share-duration").value = "604800";
	document.getElementById("item-cancel").textContent = "Cancel";
	setItemError("");
	updateItemDialog(action);
	showDialog(dialog);
	if (mode === "rename" || mode === "create") {
		input.focus();
		input.select();
	} else if (mode === "move" || mode === "copy") {
		browseDestination(action, action.dropPath ?? []);
	} else if (mode === "share") {
		document.getElementById("share-duration").focus();
	} else {
		document.getElementById("item-cancel").focus();
	}
}

function closeItemDialog() {
	const action = itemAction;
	if (!action) { return; }
	itemAction = null;
	action.destination?.controller.abort();
	hideDialog(document.getElementById("item-dialog"), action.trigger);
}

function setItemError(message) {
	const error = document.getElementById("item-error");
	error.textContent = message;
	error.hidden = !message;
}

function updateItemDialog(action) {
	const submit = document.getElementById("item-submit");
	const isMove = action.mode === "move";
	submit.textContent = action.mode === "copy" ? "Copy here" : isMove ? "Move here" : action.mode === "restore" && action.destination
		? "Restore here" : itemActionLabel[action.mode];
	submit.classList.toggle("btn-danger", action.mode === "delete" || action.mode === "revoke");
	document.getElementById("share-duration").disabled = action.saving || action.mode !== "share";
	document.getElementById("restore-location").disabled = action.saving;
	submit.hidden = Boolean(action.complete);
	submit.disabled = action.saving || action.complete || (isMove && (!action.destination || action.source === action.destination.id));
	document.getElementById("rename-name").disabled = action.saving || (action.mode !== "rename" && action.mode !== "create");
	document.getElementById("move-fields").inert = action.saving;
	document.getElementById("item-cancel").textContent = action.saving ? "Close" : "Cancel";
	document.getElementById("item-form").setAttribute("aria-busy", String(action.saving));
}

function browseDestination(action, path) {
	document.getElementById("move-fields").hidden = false;
	if (action.mode === "restore") {
		document.getElementById("restore-location").hidden = true;
		document.getElementById("restore-description").hidden = true;
		document.getElementById("item-dialog").setAttribute("aria-describedby", "item-name move-path");
	}
	action.destination?.controller.abort();
	action.destination = { path, id: path.at(-1)?.id ?? null, cursor: null, loaded: false, loading: false, controller: new AbortController() };
	const location = document.getElementById("move-path");
	location.textContent = [driveTitle, ...path.map(folder => folder.name)].join(" / ");
	document.getElementById("move-up").hidden = path.length === 0;
	document.getElementById("move-list").replaceChildren();
	setItemError("");
	updateItemDialog(action);
	location.focus();
	void loadDestinations(action);
}

async function loadDestinations(action) {
	const page = action.destination;
	if (action.saving || page.loading || (page.loaded && !page.cursor)) { return; }
	const button = document.getElementById("move-more");
	const feedback = document.getElementById("move-feedback");
	const list = document.getElementById("move-list");
	const focused = document.activeElement === button;
	page.loading = true;
	button.disabled = true;
	button.hidden = !page.loaded;
	feedback.textContent = "Loading folders…";
	feedback.classList.remove("error");
	feedback.hidden = false;
	let error = "";
	let firstNewFolder;
	try {
		const data = await requestListPage("folder", page.id, page.cursor, page.controller.signal);
		if (itemAction !== action || action.destination !== page) { return; }
		const items = document.createDocumentFragment();
		for (const folder of data.items) {
			// Exclude the moving folder and the route into its descendants.
			if (action.kind === "folder" && folder.id === action.item.id ||
				action.batch?.some(entry => entry.kind === "folder" && entry.item.id === folder.id)) { continue; }
			const entry = document.createElement("li");
			const open = document.createElement("button");
			open.type = "button";
			open.className = "move-folder";
			open.textContent = folder.name;
			open.addEventListener("click", () => browseDestination(action, [...page.path, folder]));
			entry.appendChild(open);
			items.appendChild(entry);
			firstNewFolder ||= open;
		}
		list.appendChild(items);
		page.loaded = true;
		page.cursor = data.next_cursor || null;
	} catch (err) {
		error = `Could not load folders. ${errorMessage(err)}`;
	} finally {
		if (itemAction === action && action.destination === page) {
			page.loading = false;
			button.disabled = false;
			button.hidden = !error && !page.cursor;
			button.textContent = error ? "Retry folders" : "Show more folders";
			feedback.textContent = error || (!list.childElementCount && !page.cursor ? "No subfolders." : "");
			feedback.classList.toggle("error", Boolean(error));
			feedback.hidden = !feedback.textContent;
			if (focused && (document.activeElement === button || document.activeElement === document.body)) {
				(error ? button : firstNewFolder || document.getElementById("move-path")).focus();
			}
		}
	}
}

const pendingMoves = new Set();

function moveKey(kind, id) { return `${kind}:${id}`; }

async function moveItem(kind, id, destination, source) {
	const key = moveKey(kind, id);
	if (pendingMoves.has(key)) { throw new Error("A move for this item is already in progress."); }
	pendingMoves.add(key);
	try {
		return await api(`/api/v1/${kind}s/${encodeURIComponent(id)}`, {
			method: "PATCH", headers: sourceHeaders(source),
			body: JSON.stringify({ [kind === "folder" ? "parent_id" : "folder_id"]: destination }),
		});
	} finally {
		pendingMoves.delete(key);
	}
}

function refreshAfterMove(kind, source, destination) {
	if (listings[kind]?.folderId === currentFolderId && (currentFolderId === source || currentFolderId === destination)) {
		void reloadListing(kind, currentFolderId, true);
	}
}

async function submitItemAction(event) {
	event.preventDefault();
	const action = itemAction;
	if (!action || action.saving || action.complete) { return; }
	if (action.epoch !== session.read()?.epoch) { closeItemDialog(); return; }
	if (action.batch) { return submitDirectoryBatch(action); }
	if (["move", "delete", "restore"].includes(action.mode) && batchBusy()) { return; }
	const { mode, kind, item, source } = action;
	if (mode === "create") {
		const name = document.getElementById("rename-name").value.trim();
		if (!name || /[\\/]/.test(name)) { setItemError("Enter a file name without path separators."); return; }
		if (!directoryIsOpen() || source !== currentFolderId || action.upload.epoch !== session.read()?.epoch) { closeItemDialog(); return; }
		action.saving = true;
		closeItemDialog();
		startUpload([new File([], name)], action.upload, true);
		return;
	}
	const target = action.destination?.id ?? null;
	let path = `/api/v1/${kind}s/${encodeURIComponent(item.id)}`;
	let method = mode === "delete" ? "DELETE" : "PATCH";
	let body;
	if (mode === "rename") {
		const name = document.getElementById("rename-name").value.trim();
		if (!name) { setItemError("Enter a name."); return; }
		body = { name };
	} else if (mode === "move") {
		if (!action.destination || target === source) { return; }
	} else if (mode === "restore") {
		path = `/api/v1/trash/${kind}/${encodeURIComponent(item.id)}/restore`;
		method = "POST";
		body = action.destination ? { destination_id: target } : {};
	} else if (mode === "share") {
		path += "/shares";
		method = "POST";
		body = { expires_in_seconds: Number(document.getElementById("share-duration").value) };
	} else if (mode === "revoke") {
		path = `/api/v1/shares/${encodeURIComponent(item.id)}`;
		method = "DELETE";
	}
	const epoch = session.read()?.epoch;
	action.saving = true;
	setItemError("");
	updateItemDialog(action);
	document.getElementById("item-cancel").focus();
	let data;
	try {
		const res = mode === "move" ? await moveItem(kind, item.id, target, source)
			: await api(path, { method, headers: mode === "delete" ? sourceHeaders(source) : {}, body: body && JSON.stringify(body) });
		if (session.read()?.epoch !== epoch) { return; }
		if (!res.ok) {
			if (itemAction === action && res.data?.error?.code === "restore_destination_required") {
				action.saving = false;
				browseDestination(action, []);
				setItemError(errorMessage(res.data));
				return;
			}
			throw new Error(errorMessage(res.data));
		}
		data = res.data;
	} catch (error) {
		if (session.read()?.epoch !== epoch) { return; }
		const description = mode === "delete" ? `move ${kind} to Trash` : `${mode} ${kind}`;
		const message = `Could not ${description}. ${errorMessage(error)}`;
		if (itemAction === action) {
			action.saving = false;
			updateItemDialog(action);
			setItemError(message);
		} else {
			showStatus(message, true);
		}
		return;
	}
	if (session.read()?.epoch !== epoch) { return; }
	if (mode === "delete" || mode === "restore") { thumbnailObserver?.invalidate(); }
	const dialogStillOpen = itemAction === action;
	if (dialogStillOpen) { closeItemDialog(); }
	if (mode === "share") {
		if (dialogStillOpen && data?.url) {
			openShareModal(item, data.url, data.expires_at, action.trigger);
		} else {
			showStatus("Public link created.");
		}
		return;
	}
	if (mode === "restore" || mode === "revoke") {
		const view = mode === "restore" ? "trash" : "shares";
		if (catalog?.view === view) {
			document.getElementById("catalog-heading").focus();
			showCatalog(view);
		}
		showStatus(mode === "restore" ? "Item restored." : "Public link revoked.");
		return;
	}
	if ((mode === "move" || mode === "delete") && action.selected && action.selected === selectedEntries.get(action.key)) {
		selectedEntries.delete(action.key);
		if (selectedEntries.size) { updateDirectorySelection(); }
		else { clearDirectorySelection(); }
	}
	if (catalog?.view === "starred") { showCatalog("starred"); }
	else if (mode === "move") { refreshAfterMove(kind, source, target); }
	else if (currentFolderId === source) { void reloadListing(kind, currentFolderId, true); }
	const result = { rename: "renamed", move: "moved", delete: "moved to Trash" };
	showStatus(`${kind === "folder" ? "Folder" : "File"} ${result[mode]}.`);
	if (mode === "delete") { void loadProfile(); }
}

function bindItemDialog() {
	const cancel = () => {
		if (itemAction && activeBatch === itemAction) {
			itemAction.stop = true;
			document.getElementById("item-cancel").textContent = "Stopping after current item…";
		} else { closeItemDialog(); }
	};
	bindDialog(document.getElementById("item-dialog"), cancel);
	document.getElementById("item-cancel").addEventListener("click", cancel);
	document.getElementById("item-form").addEventListener("submit", submitItemAction);
	document.getElementById("restore-location").addEventListener("click", () => browseDestination(itemAction, []));
	document.getElementById("move-more").addEventListener("click", () => loadDestinations(itemAction));
	document.getElementById("move-up").addEventListener("click", () => {
		browseDestination(itemAction, itemAction.destination.path.slice(0, -1));
	});
}

async function createFolder(name) {
	const folderId = currentFolderId;
	const res = await api("/api/v1/folders", {
		method: "POST",
		body: JSON.stringify({ name, parent_id: folderId }),
	});
	if (res.ok) { void reloadListing("folder", folderId, true); return true; }
	showStatus(errorMessage(res.data) || "Failed to create folder", true);
	return false;
}

function directoryIsOpen() {
	return explorer.view === "files" && cardWorkspaceOpen();
}

function uploadDestination(target = null) {
	if (!directoryIsOpen()) { return null; }
	return {
		folderId: target ? target.dataset.dropFolder || null : currentFolderId,
		name: target?.dataset.dropName ?? [driveTitle, ...folderPath.map(folder => folder.name)].join(" / "),
		epoch: session.read()?.epoch,
	};
}

const archiveLimit = 100;

async function downloadEntries(entries) {
	if (!entries.length || marquee?.geometry) { return; }
	if (entries.length === 1 && entries[0].kind === "file") { return downloadFile(entries[0].item); }
	if (entries.length > archiveLimit) { showStatus("Select up to 100 items for a ZIP download.", true); return; }
	const items = entries.map(({ kind, item }) => ({ kind, id: item.id }));
	const controller = new AbortController();
	const epoch = session.read()?.epoch;
	activeTransfers.add(controller);
	try {
		const { ok, data } = await api("/api/v1/archives/download-ticket", {
			method: "POST", signal: controller.signal, body: JSON.stringify({ items })
		});
		checkAbort(controller.signal);
		if (session.read()?.epoch !== epoch) { return; }
		if (!ok) { throw new Error(data?.error?.message || "Cannot prepare archive."); }
		if (typeof data?.url !== "string" || !/^\/dl\/archives\/[A-Za-z0-9_-]{43}$/.test(data.url)) {
			throw new Error("Invalid archive download response.");
		}
		const url = new URL(data.url, location.origin);
		if (url.origin !== location.origin || url.pathname !== data.url) { throw new Error("Invalid archive download response."); }
		const link = document.createElement("a");
		link.href = url.href;
		link.download = "GoCloudEngine.zip";
		link.rel = "noreferrer";
		document.body.appendChild(link);
		link.click();
		link.remove();
		showStatus("Archive download requested in your browser.");
	} catch (error) {
		if (error?.name !== "AbortError" && session.read()?.epoch === epoch) { showStatus(errorMessage(error), true); }
	} finally { activeTransfers.delete(controller); }
}

async function downloadFile(f) {
    const controller=new AbortController(), epoch=session.read()?.epoch;
    activeTransfers.add(controller);
    try {
        const res=await fetchWithAuth(`/api/v1/files/${encodeURIComponent(f.id)}${f.historical ? "/versions/" + encodeURIComponent(f.version_id) : ""}/download-ticket`,{method:"POST",signal:controller.signal});
        if(!res.ok){await res.body?.cancel();throw new Error(`Download failed (${res.status})`);}
        const data=await res.json();
        checkAbort(controller.signal);
        if(session.read()?.epoch!==epoch){return;}
        if(typeof data.url!=="string" || !data.url.startsWith("/dl/")) { throw new Error("Invalid download response"); }
        const url=new URL(data.url,window.location.origin);
        if(url.origin!==window.location.origin || url.search || url.hash ||
           url.pathname.split('/').length!==4 || url.pathname.split('/')[1]!=='dl' ||
           url.pathname.split('/')[2]!==String(f.id).toLowerCase() || !/^[A-Za-z0-9_-]{43}$/.test(url.pathname.split('/')[3])){
            throw new Error("Invalid download response");
        }
        const a=document.createElement("a");a.href=url.href;a.download=f.name;a.rel="noreferrer";
        document.body.appendChild(a);a.click();a.remove();
        showStatus("Download requested in your browser.");
    } catch(error) {
        if(error?.name!=='AbortError'){showStatus(errorMessage(error)||"Download failed",true);}
    } finally {activeTransfers.delete(controller);}
}

/* ---------------- helpers ---------------- */

function fileSize(file) {
	const { byteCount, formatBytes } = StorageMetrics;
	return formatBytes(byteCount(file.size_exact ?? file.size));
}

const fileDateFormat = new Intl.DateTimeFormat("en", { day: "numeric", month: "short", year: "numeric" });

function formatDate(value) {
	if (!value) { return ""; }
	const date = new Date(value);
	if (Number.isNaN(date.getTime())) { return ""; }
	return fileDateFormat.format(date);
}

/* ---------------- index page wiring ---------------- */

async function initIndex() {
	if (!getToken()) { redirectToLogin(); return; }
	const loading = loadProfile();
	// Only a fresh root entry needs the profile before rendering. An existing
	// entry at / is an explicit Home visit, including reload and history restore.
	const freshRoot = location.pathname === "/" && !(history.state?.path === "/" && history.state.key);
	const path = freshRoot && startPage(await loading) === "files" ? "/files" : location.pathname;
	if (redirectingToLogin || pageParked || reloadIfSessionChanged()) { return; }
	document.getElementById("app").hidden = false;
	const [, profile] = await Promise.all([initNavigation(path), loading]);
	const epoch = session.read()?.epoch;
	const restored = profile?.id && await restoreTransfers(profile.id, epoch);
	if (session.read()?.epoch === epoch) { renderHomeTransfers(restored ? "ready" : "error"); }
}

function bindIndex() {
	bindDirectoryItems();
	bindHome();
	for (const kind of ["folder", "file"]) {
		for (const action of ["more", "retry"]) {
			document.getElementById(`${kind}-${action}`).addEventListener("click", () => loadCatalogPage(kind));
		}
	}
	const fileInput = document.getElementById("file-input");
	bindTransfers();
	const newFolderForm = document.getElementById("new-folder-form");
	const newFolderName = document.getElementById("new-folder-name");
	const newFolderCancel = document.getElementById("new-folder-cancel");
	const createDisclosure = document.getElementById("directory-create");
	const createToggle = createDisclosure.querySelector("summary");
	const signOutBtn = document.getElementById("sign-out");
	const sidebarToggle = document.getElementById("sidebar-toggle");
	const sidebarClose = document.getElementById("sidebar-close");
	const sidebarBackdrop = document.getElementById("sidebar-backdrop");
	const sidebar = document.getElementById("sidebar");

	let pickerDestination;
	const chooseFiles = () => {
		pickerDestination = uploadDestination();
		if (pickerDestination) { fileInput.click(); }
	};
	for (const id of ["upload", "home-upload"]) {
		document.getElementById(id).addEventListener("click", () => { closeSidebar(); showFolderForAction(); chooseFiles(); });
	}
	fileInput.addEventListener("cancel", () => { pickerDestination = null; });
	fileInput.addEventListener("change", () => {
		const files = Array.from(fileInput.files);
		const destination = pickerDestination ?? uploadDestination();
		pickerDestination = null;
		// Reset immediately so the same local file can be selected again.
		fileInput.value = "";
		startUpload(files, destination);
	});

	let folderTrigger;
	const openFolderForm = (trigger) => {
		if (!directoryIsOpen()) { return; }
		folderTrigger = trigger;
		newFolderForm.hidden = false;
		newFolderName.focus();
	};
	const closeForm = () => {
		const focused = newFolderForm.contains(document.activeElement);
		newFolderForm.reset();
		newFolderForm.hidden = true;
		if (focused) {
			const target = folderTrigger?.getClientRects().length && !folderTrigger.closest("[inert]")
				? folderTrigger : createToggle;
			target.focus();
		}
	};
	for (const id of ["new-folder", "home-new-folder"]) {
		const trigger = document.getElementById(id);
		trigger.addEventListener("click", () => {
			closeSidebar();
			showFolderForAction();
			openFolderForm(trigger);
		});
	}
	document.getElementById("file-browser").addEventListener("click", (event) => {
		const button = event.target.closest("[data-directory-action]");
		if (button?.dataset.directoryAction === "upload") { chooseFiles(); }
		else if (button?.dataset.directoryAction === "new-file") {
			createDisclosure.open = false;
			const upload = uploadDestination();
			if (upload) { openItemDialog("create", { kind: "file", item: { name: upload.name }, upload, trigger: createToggle }); }
		} else if (button?.dataset.directoryAction === "new-folder") {
			createDisclosure.open = false;
			openFolderForm(createToggle);
		}
	});
	createDisclosure.addEventListener("keydown", (event) => {
		if (event.key !== "Escape" || !createDisclosure.open) { return; }
		event.preventDefault();
		createDisclosure.open = false;
		createToggle.focus();
	});
	createDisclosure.addEventListener("focusout", (event) => {
		if (!createDisclosure.contains(event.relatedTarget)) { createDisclosure.open = false; }
	});
	document.addEventListener("pointerdown", (event) => {
		if (createDisclosure.open && !createDisclosure.contains(event.target)) { createDisclosure.open = false; }
	});
	newFolderForm.addEventListener("submit", async (event) => {
		event.preventDefault();
		const name = newFolderName.value.trim();
		if (!name || !directoryIsOpen()) { return; }
		try {
			if (await createFolder(name)) {
				closeForm();
				showStatus("Folder created");
			}
		} catch {
			showStatus("Could not create the folder. Check the directory before trying again.", true);
		}
	});
	newFolderCancel.addEventListener("click", closeForm);
	newFolderForm.addEventListener("keydown", (event) => {
		if (event.key === "Escape") { event.preventDefault(); closeForm(); }
	});

	signOutBtn.addEventListener("click", async () => {
		resetSelectionWorkspace(null);
		const originalSession = session.read();
		if (!originalSession) { reloadSessionPage(); return; }
		cancelTransfers();
		closePreview();
		document.getElementById("app").hidden = true;
		await session.logout(originalSession);
		if (!pageParked && !reloadingSessionPage) { redirectToLogin(false); }
	});

	desktopLayout = window.matchMedia("(min-width: 1024px)");
	closeSidebar();
	desktopLayout.addEventListener("change", closeSidebar);
	sidebarToggle.addEventListener("click", () => {
		closeItemMenu();
		setSidebarOpen(true);
	});
	sidebarClose.addEventListener("click", closeSidebar);
	sidebarBackdrop.addEventListener("click", closeSidebar);
	const accountLink = sidebar.querySelector(".account-link");
	const accountRow = accountLink.closest(".sidebar-account");
	const profileDetails = document.getElementById("profile-details");
	const resetEmailDisclosure = () => accountRow.classList.remove("email-dismissed");
	accountLink.addEventListener("focus", resetEmailDisclosure);
	accountLink.addEventListener("pointerenter", resetEmailDisclosure);
	sidebar.addEventListener("keydown", (event) => {
		if (event.key === "Escape" && event.target === accountLink && !profileDetails.hidden &&
			getComputedStyle(profileDetails).visibility === "visible") {
			event.preventDefault();
			accountRow.classList.add("email-dismissed");
			return;
		}
		if (!sidebar.classList.contains("is-open")) { return; }
		if (event.key === "Escape") { event.preventDefault(); closeSidebar(); }
		else { containTab(event); }
	});

	bindDirectoryDrop();
	bindBeta5Catalog();
	bindItemMenu();
	bindItemDialog();
	bindPreview();
}

/* ---------------- bootstrap ---------------- */

document.addEventListener("DOMContentLoaded", async () => {
	await session.load();
	observedEpoch = session.read()?.epoch ?? session.epoch();

	const app = document.getElementById("app");
	if (app) {
		// Main page: guard client-side, redirect to /login without a token.
		bindIndex();
		await initIndex();
		document.addEventListener("visibilitychange", () => {
			if (!document.hidden && document.getElementById("admin-link")?.hidden === false) { void loadProfile(); }
		});
		return;
	}

	const loginForm = document.getElementById("login-form");
	if (loginForm) {
		if (await continueIfSignedIn()) { return; }
		loginForm.addEventListener("submit", handleLogin);
		document.getElementById("show-password").addEventListener("click", event => {
			const password = document.getElementById("password");
			if (password.type === "text") { maskLoginPassword(); return; }
			password.type = "text";
			event.currentTarget.setAttribute("aria-pressed", "true");
		});
		const setup = document.getElementById("initial-setup");
		if (setup) {
			document.addEventListener("visibilitychange", async () => {
				if (document.hidden || setup.hidden) { return; }
				try {
					const response = await fetch("/setup", { redirect: "manual", cache: "no-store" });
					if (response.type === "opaqueredirect") { setup.hidden = true; }
				} catch { /* The server rechecks installation state at /setup. */ }
			});
		}
		window.addEventListener("pagehide", () => {
			loginForm.reset();
			setLoginStep(false);
			document.getElementById("login-error").hidden = true;
		});
		document.getElementById("login-back").addEventListener("click", () => {
			setLoginStep(false);
			document.getElementById("login-error").hidden = true;
			document.getElementById("totp").value = "";
			const password = document.getElementById("password");
			password.value = "";
			document.getElementById("new-password").value = "";
			password.focus();
		});
		loginForm.inert = false;
		return;
	}

	const setupForm = document.getElementById("setup-form");
	if (setupForm) {
		if (!getToken()) { redirectToLogin(); return; }
		keySettings = bindKeySettings();
		bindSettingsNavigation();
		document.getElementById("start-page").addEventListener("change", saveStartPage);
		const target = new URLSearchParams(location.search).get("return");
		if (adminRoutes.has(target)) {
			document.getElementById("setup-sign-in").href = "/login?" + new URLSearchParams({ return: target });
		}
		const passwordForm = document.getElementById("password-change-form");
		passwordForm.addEventListener("submit", handlePasswordChange);
		window.addEventListener("pagehide", () => passwordForm.reset());
		setupForm.addEventListener("submit", handleSetup);
		document.getElementById("setup-enroll").addEventListener("click", openSetupDialog);
		document.getElementById("disable-otp").addEventListener("click", openSetupDialog);
		document.getElementById("setup-confirm").addEventListener("submit", handleSetupConfirm);
		const dialog = document.getElementById("setup-dialog");
		bindDialog(dialog, closeSetupDialog);
		for (const button of dialog.querySelectorAll("[data-setup-cancel]")) {
			button.addEventListener("click", () => closeSetupDialog());
		}
		for (const button of dialog.querySelectorAll("[data-copy-target]")) {
			button.addEventListener("click", copySetupValue);
		}
		await loadSetupProfile();
		return;
	}
});
