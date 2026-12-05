(() => {
	"use strict";

	const apiRoot = "/api/v1/admin";
	const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
	const actions = {
		create_user: "Create account",
		update_user: "Update account",
		reset_password: "Reset password",
		revoke_sessions: "Revoke all sessions",
		revoke_session: "Revoke session",
		bootstrap_admin: "Set up administrator",
		promote_admin: "Promote administrator",
		recover_admin_totp: "Recover administrator TOTP",
	};
	const pages = {
		"/admin": ["Overview", "home", "Instance health, resource usage and accounts.", overviewPage],
		"/admin/users": ["Users", "user-round", "Manage access and storage quotas.", usersPage],
		"/admin/storage": ["Storage", "hard-drive", "Filesystem capacity and upload reservations.", storagePage],
		"/admin/security": ["Security", "lock-keyhole", "Two-factor authentication and account sessions.", securityPage],
		"/admin/audit": ["Audit log", "list-checks", "Review administrative changes and look up operations.", auditPage],
	};

	const get = id => document.getElementById(id);
	const nav = get("admin-nav");
	const title = get("admin-title");
	const content = get("admin-content");
	const toolbar = get("admin-actions");
	const access = get("admin-access");
	const accountLabel = get("admin-account");
	const pageStatus = get("admin-status");
	const query = new URLSearchParams(location.search);
	let me, pageLifetime, refreshPage, leaving = false;

	function node(tag, className = "", value) {
		const el = document.createElement(tag);
		if (className) { el.className = className; }
		if (value != null) { el.textContent = value; }
		return el;
	}

	function button(label, fn, className = "btn btn-secondary") {
		const el = node("button", className, label);
		el.type = "button";
		el.addEventListener("click", fn);
		return el;
	}

	function link(label, href, className = "") {
		const el = node("a", className, label);
		el.href = href;
		return el;
	}

	const unknown = value => value ?? "Unknown";
	const count = value => typeof value === "string" && /^\d+$/.test(value) ?
		BigInt(value).toLocaleString("en-US") : unknown(value?.toLocaleString("en-US"));
	const bytes = value => typeof value === "string" && /^\d+$/.test(value) ? count(value) + " B" : "Unknown";
	const quota = value => value === null ? "Unlimited" : bytes(value);
	const seconds = value => value == null ? "Unknown" : value.toLocaleString("en-US", { maximumFractionDigits: 2 }) + " s";

	function duration(value) {
		if (value == null) { return "Unknown"; }
		const days = Math.floor(value / 86400);
		const hours = Math.floor(value % 86400 / 3600);
		const minutes = Math.floor(value % 3600 / 60);
		return days ? `${days}d ${hours}h` : hours ? `${hours}h ${minutes}m` : minutes ? `${minutes}m` : seconds(value);
	}

	const timestamp = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" });
	const date = value => value && Number.isFinite(Date.parse(value)) ? timestamp.format(new Date(value)) : "Unknown";
	const role = value => ({ admin: "Administrator", user: "User" })[value] ?? "Unknown";
	const errorCode = result => result.data?.error?.code;

	function alertAt(el, message, type) {
		el.className = type ? `alert alert-${type}` : "muted";
		el.textContent = message;
		el.hidden = !message;
	}

	function clearPage() {
		pageLifetime?.abort();
		pageLifetime = null;
		refreshPage = null;
		me = null;
		content.replaceChildren();
		toolbar.replaceChildren();
		nav.replaceChildren();
		for (const el of [content, toolbar, nav, accountLabel, pageStatus, get("admin-description")]) {
			el.hidden = true;
		}
		closeEditor(true);
	}

	function signIn() {
		leaving = true;
		clearPage();
		redirectToLogin();
	}

	function deny() {
		clearPage();
		title.textContent = "Access denied";
		alertAt(access, "An administrator account is required to open this page.", "error");
		title.focus();
	}

	async function checkProfile(signal) {
		const epoch = session.read()?.epoch;
		if (!epoch) { signIn(); return null; }
		const result = await api("/api/v1/me", { cache: "no-store", signal });
		if (signal?.aborted || leaving) { return null; }
		if (result.status === 401 || session.read()?.epoch !== epoch) { signIn(); return null; }
		if (result.status === 403 || (result.ok && result.data?.role !== "admin")) { deny(); return null; }
		if (!result.ok || !result.data) { throw new Error("Unable to verify administrator access."); }
		return result.data;
	}

	async function read(path, signal) {
		const epoch = session.read()?.epoch;
		const result = await api(apiRoot + path, { signal, cache: "no-store" });
		checkAbort(signal);
		if (result.status === 401 || session.read()?.epoch !== epoch) { signIn(); throw abortError(); }
		if (result.status === 403) { deny(); throw abortError(); }
		if (!result.ok || result.data === null) { throw new Error(errorMessage(result.data)); }
		return result.data;
	}

	function field(label, input, className = "") {
		const wrapper = node("label", "field " + className);
		wrapper.append(node("span", "field-label", label), input);
		return wrapper;
	}

	function input(name, type = "text", properties = {}) {
		return Object.assign(node("input", "input"), { name, type, ...properties });
	}

	function select(name, options) {
		const el = node("select", "input");
		el.name = name;
		for (const [value, label] of options) {
			el.add(new Option(label, value));
		}
		return el;
	}

	function filters(...fields) {
		const form = node("form", "admin-filters");
		form.addEventListener("submit", event => event.preventDefault());
		form.append(...fields);
		return form;
	}

	function accountFilters() {
		return filters(
			field("Search by email", input("q", "search", { maxLength: 254, placeholder: "Email address" }), "admin-search"),
			field("Role", select("role", [["", "All roles"], ["admin", "Administrators"], ["user", "Users"]])),
			field("Status", select("blocked", [["", "All statuses"], ["false", "Active"], ["true", "Blocked"]])),
		);
	}

	function dataTable(label, columns, rows, empty) {
		const panel = node("section", "admin-panel");
		panel.append(node("h2", "modal-title admin-section-title", label));
		if (!rows.length) {
			panel.append(node("p", "muted admin-empty", empty));
			return panel;
		}
		const scroll = node("div", "admin-table-scroll");
		scroll.tabIndex = 0;
		scroll.setAttribute("role", "region");
		scroll.setAttribute("aria-label", label);
		const grid = node("table", "admin-table");
		const header = grid.createTHead().insertRow();
		for (const name of columns) {
			const cell = node("th", "", name);
			cell.scope = "col";
			header.append(cell);
		}
		const body = grid.createTBody();
		for (const values of rows) {
			const row = body.insertRow();
			for (const value of values) {
				const cell = row.insertCell();
				cell.append(value);
			}
		}
		scroll.append(grid);
		panel.append(scroll);
		return panel;
	}

	function metrics(label, values) {
		const section = node("section");
		section.append(node("h2", "modal-title admin-section-title", label));
		const list = node("dl", "admin-grid");
		for (const [name, value] of values) {
			const card = node("div", "admin-metric");
			card.append(node("dt", "", name), node("dd", "", unknown(value)));
			list.append(card);
		}
		section.append(list);
		return section;
	}

	function loader(path, render, lifetime, status, busy) {
		let request;
		function cancel() { request?.abort(); }
		lifetime.addEventListener("abort", cancel, { once: true });
		return {
			cancel,
			async load(params = new URLSearchParams(), cursorTrail) {
				cancel();
				const signal = (request = new AbortController()).signal;
				busy(true);
				alertAt(status, "Loading…");
				try {
					const data = await read(path + (params.size ? "?" + params : ""), signal);
					render(data, cursorTrail);
					alertAt(status, "");
				} catch (error) {
					if (!signal.aborted && error.name !== "AbortError") {
						alertAt(status, error.message, "error");
					}
				} finally {
					if (!signal.aborted) { busy(false); }
				}
			},
		};
	}

	function pager(container, path, form, render, lifetime, prepare = () => true) {
		const status = node("p");
		status.setAttribute("role", "status");
		const results = node("div", "admin-results");
		const controls = node("div", "admin-page-control");
		let cursors = [null], nextCursor, timer;
		const index = node("span", "muted");
		const prev = button("Previous", () => reload(cursors.slice(0, -1)));
		const next = button("Next", () => reload([...cursors, nextCursor]));
		controls.append(prev, index, next);
		controls.hidden = true;
		container.append(status, results, controls);

		const client = loader(path, (data, cursorTrail) => {
			render(data, results);
			cursors = cursorTrail;
			nextCursor = data.next_cursor;
			index.textContent = `Page ${cursors.length}`;
			controls.hidden = cursors.length === 1 && !nextCursor;
		}, lifetime, status, pending => {
			results.setAttribute("aria-busy", String(pending));
			prev.disabled = pending || cursors.length <= 1;
			next.disabled = pending || !nextCursor;
		});

		function reload(cursorTrail = cursors) {
			clearTimeout(timer);
			const params = new URLSearchParams({ limit: "20" });
			for (const [key, value] of new FormData(form)) {
				const trimmed = value.trim();
				if (trimmed) { params.set(key, trimmed); }
			}
			if (!prepare(params)) {
				alertAt(status, "Enter valid IDs and a time range with the end after the start.", "error");
				return;
			}
			const cursor = cursorTrail.at(-1);
			if (cursor) { params.set("cursor", cursor); }
			void client.load(params, cursorTrail);
		}

		function reset(delay = 0) {
			clearTimeout(timer);
			client.cancel();
			cursors = [null];
			nextCursor = null;
			controls.hidden = true;
			results.replaceChildren();
			results.setAttribute("aria-busy", "false");
			alertAt(status, "");
			if (delay) { timer = setTimeout(reload, delay); }
			else { reload(); }
		}

		form.addEventListener("input", event => reset(event.target.matches('input:not([type="datetime-local"])') ? 280 : 0));
		lifetime.addEventListener("abort", () => clearTimeout(timer), { once: true });
		reset();
		return reset;
	}

	function summary(path, render, lifetime, container = content) {
		const status = node("p");
		status.setAttribute("role", "status");
		const results = node("div", "admin-results");
		container.append(status, results);
		const client = loader(path, data => results.replaceChildren(...render(data)), lifetime,
			status, busy => results.setAttribute("aria-busy", String(busy)));
		void client.load();
		return () => client.load();
	}

	const accountMetrics = a => [
		["Total accounts", count(a?.total)], ["Administrators", count(a?.admins)],
		["Active administrators", count(a?.active_admins)], ["Blocked accounts", count(a?.blocked)],
	];

	function overviewPage(lifetime) {
		return summary("/overview", ({ version, uptime_seconds, postgresql_ready, accounts, runtime, app_cgroup: cg, db_pool: db }) => [
			metrics("Instance", [
				["Version", version], ["Uptime", duration(uptime_seconds)],
				["PostgreSQL", postgresql_ready == null ? "Unknown" : postgresql_ready ? "Ready" : "Unavailable"],
			]),
			metrics("Accounts", accountMetrics(accounts)),
			metrics("Application resources", [
				["Memory current", bytes(cg?.memory_current_bytes)], ["Memory limit", bytes(cg?.memory_max_bytes)],
				["CPU usage", cg?.cpu_usage_microseconds == null ? "Unknown" : count(cg.cpu_usage_microseconds) + " µs"],
				["CPU quota", cg?.cpu_quota_cores == null ? "Unknown" : cg.cpu_quota_cores + " cores"],
				["Go heap objects", bytes(runtime?.heap_objects_bytes)], ["Go mapped memory", bytes(runtime?.go_mapped_bytes)],
				["Goroutines", count(runtime?.goroutines)], ["Go scheduler threads", count(runtime?.gomaxprocs)],
			]),
			metrics("PostgreSQL pool", [
				["Open connections", count(db?.open_connections)], ["In use", count(db?.in_use)],
				["Idle", count(db?.idle)], ["Maximum open", count(db?.max_open_connections)],
				["Waits", count(db?.wait_count)], ["Wait time", seconds(db?.wait_seconds)],
			]),
		], lifetime);
	}

	function storagePage(lifetime) {
		const form = accountFilters();
		content.append(form);
		return pager(content, "/storage", form, (data, results) => {
			const r = data.reconciler;
			results.replaceChildren(
				metrics("Filesystem", [
					["Total capacity", "Unknown"], ["Free space", bytes(data.available_bytes)],
					["Available inodes", count(data.available_inodes)],
				]),
				dataTable("Account usage", ["Email", "Quota", "Used", "Reserved"], data.items.map(item => [
					item.email, quota(item.quota_bytes), bytes(item.used_bytes), bytes(item.reserved_bytes),
				]), "No matching accounts."),
				metrics("Upload reconciler", [
					["Last sample", date(r?.sampled_at)], ["Journal size", bytes(r?.journal_bytes)], ["Journal rows", count(r?.rows)],
					["Quota reservations", bytes(r?.quota_reserved_bytes)], ["Disk reservations", bytes(r?.disk_reserved_bytes)],
					["Pending", count(r?.pending)], ["Committed", count(r?.committed)], ["Aborted", count(r?.aborted)],
					["Pending due", count(r?.pending_due)], ["Cleanup due", count(r?.cleanup_due)], ["Overdue", count(r?.overdue)],
					["Pending lag", seconds(r?.pending_lag_seconds)], ["Cleanup lag", seconds(r?.cleanup_lag_seconds)],
				]),
			);
		}, lifetime);
	}

	function auditChanges(changes) {
		if (!changes) { return "—"; }
		const details = node("div", "admin-change-list");
		for (const [key, label, format] of [
			["email", "Email", unknown], ["role", "Role", role],
			["blocked", "Status", value => value ? "Blocked" : "Active"], ["quota_bytes", "Quota", quota],
		]) {
			if (!Object.hasOwn(changes, "new_" + key)) { continue; }
			const value = format(changes["new_" + key]);
			const oldKey = "old_" + key;
			const change = Object.hasOwn(changes, oldKey) ? format(changes[oldKey]) + " → " + value : value;
			details.append(node("p", "", label + " · " + change));
		}
		return details;
	}

	function auditPage(lifetime) {
		const operationID = input("operation_id", "search", { maxLength: 36, value: query.get("operation_id") || "" });
		const form = filters(
			field("Operation ID", operationID, "admin-search"),
			field("Account ID", input("account_id", "search", { maxLength: 36, value: query.get("account_id") || "" }), "admin-search"),
			field("Action", select("action", [["", "All actions"], ...Object.entries(actions)])),
			field("From (local time)", input("from", "datetime-local")),
			field("To (local time, exclusive)", input("to", "datetime-local")),
		);
		content.append(form);
		return pager(content, "/audit", form, (data, results) => {
			results.replaceChildren(dataTable("Events", ["Action", "Time", "Account IDs", "Changes", "Operation ID"], data.items.map(item => {
				const action = node("span", "", actions[item.action] ?? "Unknown");
				action.append(node("span", "muted admin-cell-detail", ({ web: "Web", cli: "CLI", setup: "Setup" })[item.source] ?? "Unknown"));
				const accounts = node("div");
				for (const [label, value] of [["Actor", item.actor_id], ["Target", item.target_id], ["Session", item.family_id]]) {
					if (value) { accounts.append(node("div", "admin-id", label + " " + value)); }
				}
				return [action, date(item.occurred_at), accounts, auditChanges(item.changes), node("code", "admin-id", item.operation_id)];
			}), "No matching events."));
		}, lifetime, params => {
			for (const key of ["operation_id", "account_id"]) {
				if (params.has(key) && !uuid.test(params.get(key))) { return false; }
			}
			for (const key of ["from", "to"]) {
				if (!params.has(key)) { continue; }
				const stamp = new Date(params.get(key));
				if (!Number.isFinite(stamp.getTime())) { return false; }
				params.set(key, stamp.toISOString());
			}
			return !params.has("from") || !params.has("to") || params.get("from") < params.get("to");
		});
	}

	async function initialize() {
		if (leaving || pageLifetime) { return; }
		const lifetime = new AbortController();
		pageLifetime = lifetime;
		try {
			const profile = await checkProfile(lifetime.signal);
			if (!profile || lifetime.signal.aborted) { return; }
			me = profile;
		} catch {
			if (!lifetime.signal.aborted) {
				alertAt(access, "Unable to verify access. Reload the page to try again.", "error");
				pageLifetime = null;
			}
			return;
		}
		const [name, , description, page] = pages[location.pathname];
		document.title = name + " — GoCloudEngine";
		for (const [path, [label, icon]] of Object.entries(pages)) {
			const entry = link(label, path, "sidebar-link");
			// Icon names come from the page map.
			entry.insertAdjacentHTML("afterbegin", iconMarkup(icon));
			if (path === location.pathname) { entry.setAttribute("aria-current", "page"); }
			nav.append(entry);
		}
		title.textContent = name;
		get("admin-description").textContent = description;
		get("admin-description").hidden = false;
		accountLabel.textContent = me.email;
		accountLabel.hidden = nav.hidden = toolbar.hidden = content.hidden = false;
		access.hidden = true;
		toolbar.append(button("Refresh", () => refreshPage?.()));
		refreshPage = page(lifetime.signal);
	}

	document.addEventListener("DOMContentLoaded", async () => {
		await session.load();
		void initialize();
	});
	window.addEventListener("pagehide", () => clearPage());
	window.addEventListener("pageshow", event => {
		if (event.persisted) { void initialize(); }
	});
	document.addEventListener("visibilitychange", () => {
		if (!document.hidden && me && pageLifetime) {
			void checkProfile(pageLifetime.signal).catch(() => {});
		}
	});

	const dialog = get("admin-dialog");
	const dialogTitle = get("admin-dialog-title");
	const dialogDescription = get("admin-dialog-description");
	const dialogBody = get("admin-dialog-body");
	const dialogClose = get("admin-dialog-close");
	let editor;

	function closeEditor(force = false) {
		if (!editor || (editor.busy && !force)) { return; }
		const current = editor;
		editor = null;
		current.form?.reset();
		dialogBody.querySelector("form")?.reset();
		dialogBody.replaceChildren();
		dialogClose.disabled = false;
		hideDialog(dialog, current.trigger);
		if (!current.trigger?.isConnected && !title.closest("[hidden]")) { title.focus(); }
	}
	bindDialog(dialog, closeEditor);
	dialogClose.addEventListener("click", () => closeEditor());

	function editorStep(label, description, body, focus) {
		dialogTitle.textContent = label;
		dialogDescription.textContent = description;
		dialogBody.replaceChildren(body);
		showDialog(dialog);
		(focus || dialogTitle).focus();
	}

	function submitButton(label) {
		const submit = node("button", "btn btn-primary", label);
		submit.type = "submit";
		return submit;
	}

	function formAlert() {
		const error = node("p");
		error.setAttribute("role", "alert");
		error.hidden = true;
		return error;
	}

	function formActions(...buttons) {
		const footer = node("div", "modal-actions");
		footer.append(...buttons);
		return footer;
	}

	function usersPage(lifetime) {
		const form = accountFilters();
		content.append(form);
		toolbar.prepend(button("Create account", event => editAccount(event.currentTarget, null), "btn btn-primary"));
		return pager(content, "/users", form, (data, results) => {
			results.replaceChildren(dataTable("Accounts", ["Email", "Role", "Status", "Quota", "Actions"], data.items.map(item => {
				const links = node("div", "admin-row-actions");
				links.append(
					button("Edit", event => editAccount(event.currentTarget, item)),
					link("Security", "/admin/security?" + new URLSearchParams({ account_id: item.id }), "btn btn-ghost"),
				);
				const status = node("span", "", item.blocked_at ? "Blocked" : "Active");
				if (item.password_change_required) {
					status.append(node("span", "muted admin-cell-detail", "Password change required"));
				}
				return [item.email, role(item.role), status, quota(item.quota_bytes), links];
			}), "No matching accounts."));
		}, lifetime);
	}

	function editAccount(trigger, account) {
		const form = node("form", "admin-dialog-form");
		const email = input("email", "email", { required: true, maxLength: 254, value: account?.email ?? "" });
		const accessRole = select("role", [["user", "User"], ["admin", "Administrator"]]);
		accessRole.value = account?.role ?? "user";
		const blocked = select("blocked", [["false", "Active"], ["true", "Blocked"]]);
		blocked.value = String(Boolean(account?.blocked_at));
		const password = input("temporary_password", "password", { required: true, autocomplete: "new-password" });
		const quotaMode = select("quota_mode", [
			["", account ? "Keep current · " + quota(account.quota_bytes) : "Instance default"],
			["limited", "Set a limit in bytes"], ["unlimited", "Unlimited"],
		]);
		const limit = input("quota_bytes", "text", {
			inputMode: "numeric", pattern: "0|[1-9][0-9]{0,18}", maxLength: 19,
			value: account?.quota_bytes ?? "", disabled: true,
		});
		const limitField = field("Quota in bytes", limit);
		limitField.hidden = true;
		quotaMode.addEventListener("change", () => {
			const limited = quotaMode.value === "limited";
			limitField.hidden = limit.disabled = !limited;
			limit.required = limited;
		});
		const error = formAlert();
		form.append(field("Email", email), field("Role", accessRole),
			account ? field("Status", blocked) : field("Temporary password", password),
			field("Storage quota", quotaMode), limitField, error,
			formActions(button("Cancel", () => closeEditor()), submitButton("Continue")));
		const label = account ? "Edit account" : "Create account";
		const description = account?.email ?? "The user will choose a new password at first sign-in.";
		const targetID = account?.id ?? crypto.randomUUID();
		editor = { form, trigger, restore: () => editorStep(label, description, form, email) };
		form.addEventListener("submit", event => {
			event.preventDefault();
			const values = {};
			if (!account || email.value.trim() !== account.email) { values.email = email.value.trim(); }
			if (!account || accessRole.value !== account.role) { values.role = accessRole.value; }
			if (account && blocked.value !== String(Boolean(account.blocked_at))) { values.blocked = blocked.value === "true"; }
			if (!account) { values.temporary_password = password.value; }
			if (quotaMode.value === "unlimited") { values.quota_bytes = null; }
			if (quotaMode.value === "limited") {
				if (BigInt(limit.value) > 9223372036854775807n) {
					alertAt(error, "Enter a quota between 0 and 9223372036854775807 bytes.", "error");
					limit.focus();
					return;
				}
				values.quota_bytes = limit.value;
			}
			if (!Object.keys(values).length) {
				alertAt(error, "Change a field before continuing.", "error");
				return;
			}
			alertAt(error, "");
			confirmOperation(account ? "update_user" : "create_user", targetID, values, account?.email ?? values.email);
		});
		editor.restore();
	}

	function securityPage(lifetime) {
		const head = node("div", "admin-results");
		const manage = node("section", "admin-results");
		const picker = node("div", "admin-results");
		const selected = node("div", "admin-results");
		const status = formAlert();
		let selection, target, refreshPicker;
		const choose = button("Find account", () => {
			picker.hidden = !picker.hidden;
			choose.setAttribute("aria-expanded", String(!picker.hidden));
			if (!picker.hidden && !refreshPicker) {
				const form = accountFilters();
				picker.append(form);
				refreshPicker = pager(picker, "/users", form, (data, results) => {
					results.replaceChildren(dataTable("Matching accounts", ["Email", "Role", "Actions"], data.items.map(item => [
						item.email, role(item.role), button("Manage", () => selectAccount(item.id, true)),
					]), "No matching accounts."));
				}, lifetime);
			}
			if (!picker.hidden) { picker.querySelector('input[name="q"]').focus(); }
		});
		choose.setAttribute("aria-expanded", "false");
		picker.id = "security-picker";
		choose.setAttribute("aria-controls", picker.id);
		picker.hidden = true;
		const own = button("My account", () => selectAccount(me.id, true));
		const setup = link("Set up my 2FA", setupPath(), "btn btn-ghost");
		const actionRow = node("div", "admin-account-actions");
		actionRow.append(choose, own, setup);
		const heading = node("h2", "modal-title", "Manage account security");
		manage.append(heading, actionRow, picker, status, selected);
		content.append(head, manage);
		const refreshSummary = summary("/security", data => [
			metrics("Two-factor authentication", [
				["Enabled accounts", count(data.totp?.enabled)], ["Disabled accounts", count(data.totp?.disabled)],
				["Active admins without TOTP", count(data.totp?.active_admins_disabled)],
			]),
			metrics("Session health", [
				["Active sessions", count(data.sessions?.active_families)], ["Sessions with MFA", count(data.sessions?.mfa_families)],
				["Pending password changes", count(data.accounts?.password_change_required)],
			]),
		], lifetime, head);

		lifetime.addEventListener("abort", () => selection?.abort(), { once: true });
		async function selectAccount(id, focus = false) {
			selection?.abort();
			const signal = (selection = new AbortController()).signal;
			target = id;
			selected.replaceChildren();
			// A selected account may be bookmarked without retaining any credentials.
			history.replaceState(null, "", "/admin/security?" + new URLSearchParams({ account_id: id }));
			alertAt(status, "Loading account…");
			try {
				const account = await read("/users/" + id, signal);
				const accountTitle = node("h3", "modal-title", account.email);
				accountTitle.tabIndex = -1;
				const detail = node("p", "muted", account.totp_enabled ? "TOTP enabled" : "TOTP disabled");
				const controls = node("div", "admin-account-actions");
				controls.append(
					button("Reset password", event => resetPassword(event.currentTarget, account)),
					button("Revoke all sessions", event => revoke(event.currentTarget, account)),
				);
				alertAt(status, "");
				selected.append(accountTitle, detail, controls);
				pager(selected, "/users/" + id + "/sessions", node("form"), (data, results) => {
					results.replaceChildren(dataTable("Active sessions", ["Session", "Last issued", "Refresh expires", "Session expires", "Actions"], data.items.map(item => [
						node("code", "admin-id", item.family_id), date(item.last_issued_at), date(item.refresh_expires_at),
						date(item.family_expires_at), button("Revoke", event => revoke(event.currentTarget, account, item.family_id)),
					]), "No active sessions."));
				}, signal);
				if (focus) { accountTitle.focus(); }
			} catch (error) {
				if (!signal.aborted && error.name !== "AbortError") { alertAt(status, error.message, "error"); }
			}
		}

		const requested = new URLSearchParams(location.search).get("account_id");
		if (uuid.test(requested)) { void selectAccount(requested); }
		return () => {
			void refreshSummary();
			if (target) { void selectAccount(target); }
			if (!picker.hidden) { refreshPicker?.(); }
		};
	}

	function resetPassword(trigger, account) {
		const form = node("form", "admin-dialog-form");
		const password = input("temporary_password", "password", { required: true, autocomplete: "new-password" });
		form.append(field("Temporary password", password), formActions(button("Cancel", () => closeEditor()), submitButton("Continue")));
		editor = {
			form, trigger,
			restore: () => editorStep("Reset password", account.email + " will be signed out and must choose a new password.", form, password),
		};
		form.addEventListener("submit", event => {
			event.preventDefault();
			confirmOperation("reset_password", account.id, { temporary_password: password.value }, account.email);
		});
		editor.restore();
	}

	function revoke(trigger, account, familyID) {
		editor = { trigger };
		confirmOperation(familyID ? "revoke_session" : "revoke_sessions", account.id, {}, account.email, familyID);
	}

	function setupPath() {
		return "/settings/2fa?" + new URLSearchParams({ return: location.pathname });
	}

	function operationDescription(action, email, values, familyID) {
		const changes = [];
		if (Object.hasOwn(values, "email") && action !== "create_user") { changes.push("Email → " + values.email); }
		if (Object.hasOwn(values, "role")) { changes.push("Role → " + role(values.role)); }
		if (Object.hasOwn(values, "blocked")) { changes.push(values.blocked ? "Block sign-in" : "Unblock sign-in"); }
		if (Object.hasOwn(values, "quota_bytes")) { changes.push("Quota → " + quota(values.quota_bytes)); }
		if (familyID) { changes.push("Session " + familyID); }
		if (action === "reset_password" || action === "revoke_sessions") { changes.push("Sign out all sessions"); }
		return [email, ...changes].join(" · ");
	}

	async function sendOnce(path, method, body, expected, confirmation) {
		const current = session.read();
		if (!current || current.epoch !== expected) { throw abortError(); }
		const headers = { Authorization: "Bearer " + current.access, "Content-Type": "application/json" };
		if (confirmation) { headers["X-Admin-Confirmation"] = confirmation; }
		const response = await fetch(apiRoot + path, {
			method, headers, body: JSON.stringify(body), cache: "no-store",
			redirect: "error", signal: AbortSignal.timeout(15000),
		});
		const data = response.status === 204 ? null : await response.json();
		return { status: response.status, ok: response.ok, data };
	}

	function applyOperation(operation, epoch, confirmation) {
		const { action, target_id: id, family_id: family, values } = operation;
		const path = "/users/" + id;
		switch (action) {
		case "create_user": return sendOnce("/users", "POST", { target_id: id, ...values }, epoch, confirmation);
		case "update_user": return sendOnce(path, "PATCH", values, epoch, confirmation);
		case "reset_password": return sendOnce(path + "/reset-password", "POST", values, epoch, confirmation);
		case "revoke_sessions": return sendOnce(path + "/sessions", "DELETE", values, epoch, confirmation);
		case "revoke_session": return sendOnce(path + "/sessions/" + family, "DELETE", values, epoch, confirmation);
		}
	}

	function showUnknown(operationID, targetID) {
		const message = "The write outcome is unknown. Check the audit log and account state before trying again.";
		const validID = uuid.test(operationID);
		const params = new URLSearchParams(validID ? { operation_id: operationID } : { account_id: targetID });
		const audit = () => link("Check Audit log", "/admin/audit?" + params, "btn btn-secondary");
		const details = node("div");
		details.append(node("p", "alert alert-error", message));
		if (validID) { details.append(node("code", "admin-id admin-confirmation-id", operationID)); }
		details.append(formActions(audit()));
		editor.form?.reset();
		editor.form = editor.restore = null;
		editorStep("Check operation outcome", validID ? "Operation ID" : "The server did not return an operation ID.", details);
		alertAt(pageStatus, message, "error");
		if (validID) { pageStatus.append(node("code", "admin-id admin-confirmation-id", operationID)); }
		pageStatus.append(audit());
	}

	function confirmOperation(action, targetID, values, email, familyID) {
		const current = editor;
		const operation = { action, target_id: targetID, values };
		if (familyID) { operation.family_id = familyID; }
		const form = node("form", "admin-dialog-form");
		const password = input("password", "password", { required: true, autocomplete: "current-password" });
		const otp = input("totp_code", "text", {
			className: "input input-code", required: true, inputMode: "numeric",
			autocomplete: "one-time-code", maxLength: 6, pattern: "[0-9]{6}",
		});
		const error = formAlert();
		const setup = link("Set up two-factor authentication", setupPath(), "admin-setup-link");
		const back = button(current.restore ? "Back" : "Cancel", () => {
			form.reset();
			if (current.restore) { current.restore(); }
			else { closeEditor(); }
		});
		const submit = submitButton("Confirm " + actions[action].toLowerCase());
		form.append(field("Current password", password), field("Six-digit authenticator code", otp), error, setup, formActions(back, submit));

		form.addEventListener("submit", async event => {
			event.preventDefault();
			if (current.busy) { return; }
			current.busy = dialogClose.disabled = back.disabled = submit.disabled = true;
			password.readOnly = otp.readOnly = true;
			alertAt(error, "");
			const signal = pageLifetime.signal;
			const epoch = session.read()?.epoch;
			let writing = false;
			try {
				// Refresh or verify the session before sending credentials. A
				// reauth 401 may instead indicate a bad password or code.
				if (!await checkProfile(signal) || editor !== current) { return; }
				const reauth = await sendOnce("/reauth", "POST", {
					password: password.value, totp_code: otp.value, operation,
				}, epoch);
				if (editor !== current || signal.aborted) { return; }
				otp.value = "";
				if (!reauth.ok) {
					const code = errorCode(reauth);
					if (code === "totp_required") {
						alertAt(error, "Enable two-factor authentication before confirming this operation.", "error");
						setup.focus();
					} else if (code === "totp_already_used") {
						alertAt(error, "This code has already been used. Wait for the next code in your authenticator app and enter it.", "error");
						otp.focus();
					} else if (reauth.status === 403) {
						deny();
					} else {
						if (reauth.status === 401 && !await checkProfile(signal)) { return; }
						alertAt(error, code === "invalid_otp" ? "Enter a valid code from your authenticator app." : errorMessage(reauth.data), "error");
						(code === "invalid_otp" ? otp : password).focus();
					}
					return;
				}
				password.value = "";
				if (!reauth.data?.confirmation) {
					alertAt(error, "The server did not return a confirmation. Try again with a fresh code.", "error");
					return;
				}
				if (session.read()?.epoch !== epoch) { signIn(); return; }
				writing = true;
				const result = await applyOperation(operation, epoch, reauth.data.confirmation);
				writing = false;
				if (editor !== current || signal.aborted) { return; }
				if (result.ok) {
					closeEditor(true);
					if (targetID === me.id && !await checkProfile(signal)) { return; }
					alertAt(pageStatus, "Operation completed.", "success");
					title.focus({ preventScroll: true });
					refreshPage?.();
				} else if (result.status >= 500) {
					showUnknown(result.data?.operation_id, targetID);
				} else if (errorCode(result) === "totp_required") {
					alertAt(error, "Enable two-factor authentication before confirming this operation.", "error");
					setup.focus();
				} else if (result.status === 403) {
					deny();
				} else {
					if (result.status === 401 && !await checkProfile(signal)) { return; }
					const message = {
						invalid_confirmation: "The confirmation expired or is no longer valid. Confirm again with a fresh code.",
						last_active_admin: "Keep at least one active administrator. Change the role or status before continuing.",
					}[errorCode(result)] ?? errorMessage(result.data);
					alertAt(error, message, "error");
					password.focus();
				}
			} catch {
				if (signal.aborted) { return; }
				if (editor === current) {
					if (writing) { showUnknown(null, targetID); }
					else { alertAt(error, "Confirmation could not complete. Try again with a fresh code.", "error"); }
				} else if (!editor && me) {
					alertAt(pageStatus, "Operation completed. Refresh to verify your current access.", "success");
				}
			} finally {
				otp.value = "";
				if (editor === current) {
					current.busy = dialogClose.disabled = back.disabled = submit.disabled = false;
					password.readOnly = otp.readOnly = false;
				}
			}
		});
		editorStep("Confirm administrator action", operationDescription(action, email, values, familyID), form, password);
	}
})();
