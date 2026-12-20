(() => {
	"use strict";

	const apiRoot = "/api/v1/admin";
	const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
	const actions = {
		create_user: "Create account",
        delete_user: "Delete account",
		update_user: "Update account",
		reset_password: "Reset password",
		change_password: "Change own password",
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
	const fullAccount = get("admin-account-full");
	const pageStatus = get("admin-status");
	const drawer = get("admin-drawer");
	const drawerToggle = get("admin-menu-toggle");
	const drawerClose = get("admin-drawer-close");
	const compact = matchMedia("(max-width: 767px)");
	const pendingReads = new Set();
	let me, pageLifetime, refreshPage, refreshButton, activeRoute, leaving = false;
	let openDisclosure;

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

	function withIcon(el, name) {
		el.insertAdjacentHTML("afterbegin", iconMarkup(name));
		return el;
	}

	const unknown = value => value ?? "Unknown";
	const { bytes, count, counter, cpuTime, duration, sampleInterval, uint, uptime, vcpu } = AdminMetrics;

	function exactValue(text, exact) {
		if (!exact) { return text; }
		const details = node("details", "admin-exact");
		details.append(node("summary", "", text), node("span", "muted", exact));
		return details;
	}

	function byteMetric(value, unlimited) {
		const { text, exact } = bytes(value, unlimited);
		return exactValue(text, exact);
	}

	function quotaLabel(value) {
		const { text, exact } = bytes(value, true);
		return exact ? text + " (" + exact + ")" : text;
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
		activeRoute = null;
		cancelRouteMotion();
		refreshPage = null;
		refreshButton = null;
		me = null;
		closeDrawer(false);
		closeDisclosure();
		content.replaceChildren();
		toolbar.replaceChildren();
		nav.replaceChildren();
		accountLabel.textContent = fullAccount.textContent = "";
		accountLabel.parentElement.open = false;
		document.querySelector(".admin-avatar").textContent = "";
		pageStatus.replaceChildren();
		for (const el of [content, toolbar, nav, accountLabel, accountLabel.closest(".admin-profile"), drawerToggle, pageStatus, get("admin-description")]) {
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
		wrapper.append(node("span", "field-label", label));
		if (input.type === "search" && input.name === "q") {
			const search = withIcon(node("span", "input-icon-wrap"), "search");
			search.firstElementChild.classList.add("input-icon");
			input.classList.add("with-icon");
			search.append(input);
			wrapper.append(search);
		} else {
			wrapper.append(input);
		}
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

	function disclosure(className, trigger, panel) {
		const details = node("details", "admin-disclosure " + className);
		details.append(trigger, panel);
		details.open = !compact.matches;
		trigger.addEventListener("click", event => {
			if (details.open) {
				openDisclosure = null;
				return;
			}
			event.preventDefault();
			closeDisclosure();
			details.open = true;
			openDisclosure = details;
			if (details.classList.contains("admin-row-menu")) {
				details.classList.remove("opens-up");
				const box = panel.getBoundingClientRect();
				details.classList.toggle("opens-up", box.bottom > window.innerHeight && trigger.getBoundingClientRect().top > box.height);
			}
		});
		return details;
	}

	function closeDisclosure(restoreFocus = false) {
		if (!openDisclosure) { return; }
		const trigger = openDisclosure.firstElementChild;
		openDisclosure.open = false;
		openDisclosure = null;
		if (restoreFocus) { trigger.focus(); }
	}

	function filters(first, ...fields) {
		const form = node("form", "admin-filters");
		form.addEventListener("submit", event => event.preventDefault());
		const trigger = node("summary", "btn btn-secondary", "Filters");
		const countLabel = node("span");
		countLabel.hidden = true;
		trigger.append(countLabel);
		const panel = node("div", "admin-filter-fields");
		panel.append(...fields);
		form.append(first, disclosure("admin-facets", trigger, panel));
		function showCount() {
			const applied = [...panel.querySelectorAll("input, select")].filter(control => control.value).length;
			countLabel.textContent = `(${applied})`;
			countLabel.hidden = !applied;
		}
		form.addEventListener("input", showCount);
		showCount();
		return form;
	}

	function accountFilters() {
		return filters(
			field("Search by email", input("q", "search", { maxLength: 254, placeholder: "Email address" }), "admin-search"),
			field("Role", select("role", [["", "All roles"], ["admin", "Administrators"], ["user", "Users"]])),
			field("Status", select("blocked", [["", "All statuses"], ["false", "Active"], ["true", "Blocked"]])),
		);
	}

	function dataTable(label, columns, rows, empty, accounts = false) {
		if (!rows.length) { return node("p", "muted admin-empty", empty); }
		const scroll = node("div", "admin-table-scroll");
		scroll.tabIndex = 0;
		scroll.setAttribute("role", "region");
		scroll.setAttribute("aria-label", label);
		const grid = node("table", accounts ? "admin-table admin-accounts" : "admin-table");
		grid.setAttribute("role", "table");
		const head = grid.createTHead();
		head.setAttribute("role", "rowgroup");
		const header = head.insertRow();
		header.setAttribute("role", "row");
		for (const name of columns) {
			const cell = node("th", "", name);
			cell.scope = "col";
			cell.setAttribute("role", "columnheader");
			header.append(cell);
		}
		const body = grid.createTBody();
		body.setAttribute("role", "rowgroup");
		for (const values of rows) {
			const row = body.insertRow();
			row.setAttribute("role", "row");
			for (const [index, value] of values.entries()) {
				const cell = row.insertCell();
				cell.setAttribute("role", "cell");
				if (!accounts || columns[index] === "Quota") {
					const name = node("span", "admin-cell-label", columns[index]);
					name.setAttribute("aria-hidden", "true");
					cell.append(name);
				}
				cell.append(value instanceof Node ? value : node("span", "", value));
			}
		}
		scroll.append(grid);
		return scroll;
	}

	function facts(values, className = "admin-facts") {
		const list = node("dl", className);
		for (const [name, value, detail] of values) {
			const item = node("div");
			const term = node("dd");
			term.append(unknown(value));
			const label = node("dt");
			label.append(name);
			item.append(label, term);
			if (detail) { item.append(detail); }
			list.append(item);
		}
		return list;
	}

	function summaryGroup(label, values, { icon, lead } = {}) {
		const section = node("section", "admin-summary-group");
		const title = node("h2", "admin-section-title", label);
		section.append(icon ? withIcon(title, icon) : title);
		if (lead) { section.append(lead); }
		section.append(facts(values));
		return section;
	}

	function metricLead(label, value, ...detail) {
		const lead = node("div", "admin-metric-lead");
		const caption = node("div");
		caption.append(node("span", "admin-metric-label", label), node("strong", "", unknown(value)));
		lead.append(caption, ...detail);
		return lead;
	}

	function loader(path, render, lifetime, status, busy) {
		let request;
		const refresh = refreshButton;
		function cancel() { request?.abort(); }
		lifetime.addEventListener("abort", cancel, { once: true });
		return {
			cancel,
			async load(params = new URLSearchParams(), cursorTrail) {
				cancel();
				const signal = (request = new AbortController()).signal;
				pendingReads.add(signal);
				refresh.setAttribute("aria-busy", "true");
				function settled() {
					pendingReads.delete(signal);
					if (!pendingReads.size) { refreshButton?.removeAttribute("aria-busy"); }
				}
				signal.addEventListener("abort", settled, { once: true });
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
					signal.removeEventListener("abort", settled);
					settled();
					if (!signal.aborted) { busy(false); }
				}
			},
		};
	}

	function pager(container, label, path, form, render, lifetime, prepare = () => true) {
		const panel = node("section", "admin-panel");
		const status = node("p", "muted");
		status.setAttribute("role", "status");
		status.hidden = true;
		const results = node("div", "admin-results");
		const controls = node("div", "admin-page-control");
		let cursors = [null], nextCursor, timer;
		const index = node("span", "muted");
		index.tabIndex = -1;
		const prev = button("Previous", () => turn(cursors.slice(0, -1)));
		const next = button("Next", () => turn([...cursors, nextCursor]));
		controls.append(prev, index, next);
		controls.hidden = true;
		const heading = node("h2", "admin-section-title", label);
		heading.tabIndex = -1;
		panel.append(heading, status, results, controls);
		container.append(panel);

		const client = loader(path, (data, cursorTrail) => {
			if (results.contains(openDisclosure)) { closeDisclosure(); }
			render(data, results, cursorTrail);
			cursors = cursorTrail;
			nextCursor = data.next_cursor;
			index.textContent = `Page ${cursors.length}`;
			controls.hidden = cursors.length === 1 && !nextCursor;
			if (controls.hidden && document.activeElement === index) { heading.focus({ preventScroll: true }); }
		}, lifetime, status, pending => {
			results.setAttribute("aria-busy", String(pending));
			prev.disabled = pending || cursors.length <= 1;
			next.disabled = pending || !nextCursor;
		});

		function turn(cursorTrail) {
			index.focus({ preventScroll: true });
			reload(cursorTrail);
		}

		function reload(cursorTrail = cursors) {
			clearTimeout(timer);
			const params = new URLSearchParams({ limit: "20" });
			for (const [key, value] of new FormData(form)) {
				const trimmed = value.trim();
				if (trimmed) { params.set(key, trimmed); }
			}
			if (!prepare(params)) {
				alertAt(status, "Enter valid IDs and a time range with the end after the start.", "error");
				results.setAttribute("aria-busy", "false");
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
			if (results.contains(openDisclosure)) { closeDisclosure(); }
			results.replaceChildren();
			results.setAttribute("aria-busy", "true");
			alertAt(status, "Loading…");
			if (delay) { timer = setTimeout(reload, delay); }
			else { reload(); }
		}

		form.addEventListener("input", event => reset(event.target.type === "search" ? 280 : 0));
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

	function overviewPage(lifetime) {
		let live, paint;
		const epoch = session.read()?.epoch;
		const visible = () => Boolean(epoch) && !lifetime.aborted && !document.hidden && session.read()?.epoch === epoch;
		const runtimePoll = AdminRuntime.poll({
			read: signal => read("/runtime-sample", signal),
			publish: state => {
				live = state;
				paint?.();
			},
			active: visible,
		});
		lifetime.addEventListener("abort", runtimePoll.pause, { once: true });
		document.addEventListener("visibilitychange", () => {
			if (visible()) { runtimePoll.resume(); }
			else { runtimePoll.pause(); }
		}, { signal: lifetime });
		window.addEventListener("storage", event => {
			if ((event.key === "gce.session.epoch" || event.key === null) && session.read()?.epoch !== epoch) {
				signIn();
			}
		}, { signal: lifetime });

		const refresh = summary("/overview", ({ version, uptime_seconds, postgresql_ready, accounts, runtime, app_cgroup: cg, db_pool: db }) => {
			const strip = node("div", "admin-summary");
			const memoryLimit = node("span", "admin-memory-limit muted");
			const gauge = node("progress", "admin-memory-progress");
			gauge.max = 10000;
			gauge.setAttribute("aria-label", "Application cgroup memory usage");
			const memoryLead = metricLead("Application memory", "", memoryLimit, gauge);
			memoryLead.classList.add("admin-memory-lead");
			memoryLead.querySelector(".admin-metric-label").append(" ", node("small", "admin-memory-source", "cgroup"));
			const memoryCurrent = memoryLead.querySelector("strong");
			const utilization = node("span", "admin-cpu-value");
			const cpuMeta = node("dd", "admin-cpu-meta muted");
			const cpuBasis = node("span");
			const sampleDetails = node("details", "admin-cpu-sample");
			const sampleLabel = node("summary");
			const sampleExact = node("span");
			sampleDetails.append(sampleLabel, sampleExact);
			cpuMeta.append(cpuBasis, sampleDetails);
			const cpuQuota = node("span");
			const cumulative = node("span");
			const dbState = node("span", postgresql_ready ? "admin-good" : "", postgresql_ready == null ? "Unknown" : postgresql_ready ? "Ready" : "Unavailable");
			strip.append(
				summaryGroup("Instance", [
					["Version", node("code", "", unknown(version))], ["PostgreSQL", dbState],
				], { icon: "home", lead: metricLead("Uptime", uptime(uptime_seconds), accountState("Online")) }),
				summaryGroup("Application resources", [
					["CPU usage", utilization, cpuMeta], ["CPU quota", cpuQuota], ["Cumulative CPU time", cumulative],
				], { icon: "hard-drive", lead: memoryLead }),
				summaryGroup("Accounts", [
					["Administrators", counter(accounts, "admins")], ["Active administrators", counter(accounts, "active_admins")],
					["Blocked accounts", counter(accounts, "blocked")],
				], { icon: "user-round", lead: metricLead("Total accounts", counter(accounts, "total")) }),
			);

			const work = node("div", "admin-work-grid");
			const context = node("aside", "admin-context");
			const heap = bytes(runtime?.heap_objects_bytes);
			const mapped = bytes(runtime?.go_mapped_bytes);
			const currentExact = node("span");
			const limitExact = node("span");
			const memoryDetails = node("details", "admin-exact-memory");
			memoryDetails.append(node("summary", "muted", "Exact memory values"), facts([
				["Application cgroup current", currentExact], ["Application cgroup limit", limitExact],
				["Heap objects", heap.exact ?? heap.text], ["Mapped memory", mapped.exact ?? mapped.text],
			]));
			context.append(node("h2", "admin-section-title", "Go runtime"), facts([
				["Heap objects", heap.text], ["Mapped memory", mapped.text],
				["Goroutines", count(runtime?.goroutines)], ["Go scheduler threads", count(runtime?.gomaxprocs)],
			]), memoryDetails);
			work.append(poolSection(db), context);

			paint = () => {
				const data = live?.data;
				const currentValue = data ? data.memory_current_bytes : cg?.memory_current_bytes;
				const limitValue = data ? data.memory_max_bytes : cg?.memory_max_bytes;
				const current = bytes(currentValue), limit = bytes(limitValue);
				memoryCurrent.textContent = current.text;
				memoryLimit.textContent = "Limit " + limit.text;
				currentExact.textContent = current.exact ?? current.text;
				limitExact.textContent = limit.exact ?? limit.text;
				const used = uint(currentValue), max = uint(limitValue);
				const hasMemoryLimit = used !== null && Boolean(max);
				gauge.classList.toggle("is-unavailable", !hasMemoryLimit);
				if (hasMemoryLimit) {
					gauge.value = used >= max ? 10000 : Number(used * 10000n / max);
					gauge.setAttribute("aria-valuetext", current.text + " of " + limit.text);
				}

				const basis = live?.cpu.basis;
				cpuBasis.textContent = basis === "one_cpu" ? "Relative to one logical CPU" :
					basis === "capacity" ? "Relative to effective CPU capacity" : "";
				utilization.textContent = live?.cpu.text ?? (visible() ? "Measuring…" : "Unknown");
				const windowUsec = live?.cpu.elapsed;
				const sample = windowUsec ? sampleInterval(windowUsec) : null;
				const hasSample = live?.lastSample !== undefined;
				sampleLabel.textContent = sample?.text ?? "Last sample";
				sampleExact.textContent = sample ? "Exact interval " + sample.exact :
					hasSample ? new Date(live.lastSample).toLocaleTimeString() : "";
				sampleDetails.classList.toggle("is-unavailable", !sample && !hasSample);
				cpuQuota.textContent = data ? (data.cpu_quota_unlimited ? "Unlimited" : vcpu(data.cpu_quota)) : vcpu(cg?.cpu_quota_cores);
				cumulative.textContent = cpuTime(data ? data.cpu_usage_usec : cg?.cpu_usage_microseconds);
			};
			paint();
			return [strip, work];
		}, lifetime);
		runtimePoll.resume();
		return refresh;
	}

	function accountState(label, blocked = false) {
		const state = node("span", blocked ? "admin-state is-blocked" : "admin-state");
		const dot = node("span", "admin-dot");
		dot.setAttribute("aria-hidden", "true");
		state.append(dot, label);
		return state;
	}

	function accountStatus(account) {
		const status = node("span");
        if (account.deletion_started_at) {
            status.append(accountState(account.deleted_at ? "Deleted" : "Deleting", true));
            if (!account.deleted_at) {
                const errors = { database: "Database unavailable", upload_cleanup: "Upload cleanup pending retry", storage: "Storage cleanup pending retry", integrity: "Integrity check pending retry" };
                status.append(node("span", "muted admin-cell-detail", errors[account.deletion_error_code] ?? "Cleanup in progress"));
            }
            return status;
        }
        status.append(accountState(account.blocked_at ? "Blocked" : "Active", Boolean(account.blocked_at)));
		if (account.password_change_required) {
			status.append(node("span", "muted admin-cell-detail", "Password change required"));
		}
		return status;
	}

	function sectionHeader(label, detail) {
		const header = node("header", "admin-section-head");
		header.append(node("h2", "admin-section-title", label), node("span", "muted", detail));
		return header;
	}

	function poolSection(db) {
		const pool = node("section");
		const time = new Date().toLocaleTimeString(undefined, { timeStyle: "medium" });
		const panel = node("div", "admin-panel");
		const lead = node("div", "admin-pool-lead");
		const caption = node("div", "admin-pool-caption");
		const open = node("strong", "", counter(db, "open_connections"));
		open.append(node("span", "muted", " / " + counter(db, "max_open_connections")));
		caption.append(node("span", "admin-metric-label", "Open connections"), open);
		lead.append(caption);
		if (Number.isInteger(db?.max_open_connections) && db.max_open_connections > 0 && db.max_open_connections <= 24) {
			const slots = node("div", "admin-pool-slots");
			slots.setAttribute("aria-hidden", "true");
			for (let i = 0; i < db.max_open_connections; i++) {
				slots.append(node("span", i < db.in_use ? "is-busy" : i < db.open_connections ? "is-idle" : ""));
			}
			lead.append(slots);
		}
		const legend = node("div", "admin-pool-legend");
		for (const [label, value, style] of [["In use", "in_use", "is-busy"], ["Idle", "idle", "is-idle"]]) {
			const item = node("span");
			const swatch = node("i", style);
			swatch.setAttribute("aria-hidden", "true");
			item.append(swatch, node("strong", "", counter(db, value)), label);
			legend.append(item);
		}
		lead.append(legend);
		panel.append(lead, facts([
			["Maximum open", counter(db, "max_open_connections")], ["Waits", count(db?.wait_count)], ["Wait time", duration(db?.wait_seconds)],
		], "admin-metric-grid"));
		pool.append(sectionHeader("PostgreSQL pool", "Refreshed " + time), panel);
		return pool;
	}

	function storagePage(lifetime) {
		const filesystem = node("section", "admin-panel admin-filesystem");
		const reconciler = node("section", "admin-panel admin-reconciler");
		filesystem.hidden = reconciler.hidden = true;
		const form = accountFilters();
		content.append(filesystem, form);
		const refresh = pager(content, "Account usage", "/storage", form, (data, results) => {
			filesystem.replaceChildren(node("h2", "admin-section-title", "Filesystem"), facts([
				["Free space", byteMetric(data.available_bytes)], ["Available inodes", count(data.available_inodes)], ["Total capacity", "Unknown"],
			], "admin-metric-grid"));
			results.replaceChildren(dataTable("Account usage", ["Email", "Quota", "Used", "Reserved"], data.items.map(item => [
				item.email, byteMetric(item.quota_bytes, true), byteMetric(item.used_bytes), byteMetric(item.reserved_bytes),
			]), "No matching accounts."));
			const r = data.reconciler;
			const groups = node("div", "admin-reconciler-groups");
			groups.append(
				summaryGroup("Journal", [
					["Size", byteMetric(r?.journal_bytes)], ["Rows", counter(r, "rows")], ["Pending", counter(r, "pending")],
					["Committed", counter(r, "committed")], ["Aborted", counter(r, "aborted")],
				]),
				summaryGroup("Reservations", [
					["Quota reservations", byteMetric(r?.quota_reserved_bytes)], ["Disk reservations", byteMetric(r?.disk_reserved_bytes)],
				]),
				summaryGroup("Queue", [
					["Pending due", counter(r, "pending_due")], ["Cleanup due", counter(r, "cleanup_due")], ["Overdue", counter(r, "overdue")],
				]),
				summaryGroup("Lag", [["Pending lag", duration(r?.pending_lag_seconds)], ["Cleanup lag", duration(r?.cleanup_lag_seconds)]]),
			);
			reconciler.replaceChildren(sectionHeader("Upload reconciler", "Last sample · " + date(r?.sampled_at)), groups);
			filesystem.hidden = reconciler.hidden = false;
		}, lifetime);
		content.append(reconciler);
		return refresh;
	}

	function auditChanges(changes) {
		if (!changes) { return "—"; }
		const details = node("div", "admin-change-list");
		for (const [key, label, format] of [
			["email", "Email", unknown], ["role", "Role", role],
			["blocked", "Status", value => value ? "Blocked" : "Active"],
		]) {
			if (!Object.hasOwn(changes, "new_" + key)) { continue; }
			const value = format(changes["new_" + key]);
			const oldKey = "old_" + key;
			const change = Object.hasOwn(changes, oldKey) ? format(changes[oldKey]) + " → " + value : value;
			details.append(node("p", "", label + " · " + change));
		}
		if (Object.hasOwn(changes, "new_quota_bytes")) {
			const values = Object.hasOwn(changes, "old_quota_bytes")
				? [changes.old_quota_bytes, changes.new_quota_bytes] : [changes.new_quota_bytes];
			const quota = values.map(value => bytes(value, true));
			const text = "Quota · " + quota.map(value => value.text).join(" → ");
			const exact = quota.some(value => value.exact)
				? "Quota · " + quota.map(value => value.exact ?? value.text).join(" → ") : null;
			const line = node("div");
			line.append(exactValue(text, exact));
			details.append(line);
		}
		return details;
	}

	function auditPage(lifetime) {
		const query = new URLSearchParams(location.search);
		const operationID = input("operation_id", "search", { maxLength: 36, value: query.get("operation_id") || "" });
		const form = filters(
			field("Operation ID", operationID, "admin-search"),
			field("Account ID", input("account_id", "search", { maxLength: 36, value: query.get("account_id") || "" }), "admin-search"),
			field("Action", select("action", [["", "All actions"], ...Object.entries(actions)])),
			field("From (local time)", input("from", "datetime-local")),
			field("To (local time, exclusive)", input("to", "datetime-local")),
		);
		content.append(form);
		form.classList.add("admin-audit-filters");
		return pager(content, "Events", "/audit", form, (data, results) => {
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

	const routeKey = () => location.pathname + location.search;

	async function renderRoute(focus = false) {
		if (leaving || activeRoute === routeKey()) { return; }
		const page = pages[location.pathname];
		if (!page) { return; }
		pageLifetime?.abort();
		const lifetime = new AbortController();
		pageLifetime = lifetime;
		activeRoute = routeKey();
		refreshPage = refreshButton = null;
		closeEditor(true);
		closeDrawer(false);
		closeDisclosure();
		content.replaceChildren();
		toolbar.replaceChildren();
		alertAt(pageStatus, "");
		content.hidden = toolbar.hidden = true;

		const [name, , description, render] = page;
		document.title = name + " — GoCloudEngine";
		title.textContent = name;
		get("admin-description").textContent = description;
		get("admin-description").hidden = false;
		for (const entry of nav.querySelectorAll("a")) {
			if (entry.pathname === location.pathname) { entry.setAttribute("aria-current", "page"); }
			else { entry.removeAttribute("aria-current"); }
		}
		alertAt(access, me ? "Loading…" : "Checking access…");
		if (focus) {
			window.scrollTo(0, 0);
			title.focus({ preventScroll: true });
			animateRouteHeading(title);
		}

		try {
			const profile = await checkProfile(lifetime.signal);
			if (!profile || lifetime.signal.aborted) { return; }
			me = profile;
		} catch {
			if (!lifetime.signal.aborted) {
				clearPage();
				alertAt(access, "Unable to verify access. Reload the page to try again.", "error");
			}
			return;
		}
		if (!nav.childElementCount) {
			for (const [path, [label, icon]] of Object.entries(pages)) {
				const entry = withIcon(link(label, path, "sidebar-link"), icon);
				if (path === location.pathname) { entry.setAttribute("aria-current", "page"); }
				nav.append(entry);
			}
		}
		accountLabel.textContent = fullAccount.textContent = me.email;
		document.querySelector(".admin-avatar").textContent = Array.from(me.email)[0]?.toUpperCase() ?? "";
		accountLabel.hidden = accountLabel.closest(".admin-profile").hidden = false;
		drawerToggle.hidden = nav.hidden = toolbar.hidden = content.hidden = false;
		alertAt(access, "");
		refreshButton = withIcon(button("Refresh", () => refreshPage?.()), "loader-circle");
		toolbar.append(refreshButton);
		refreshPage = render(lifetime.signal);
	}

	function closeDrawer(restoreFocus = true) {
		if (!drawer.open) { return; }
		drawerToggle.setAttribute("aria-expanded", "false");
		hideDialog(drawer, restoreFocus ? drawerToggle : null);
	}

	function syncCompactLayout() {
		const focused = document.activeElement;
		const sidebar = document.querySelector(".admin-sidebar");
		const footer = document.querySelector(".admin-sidebar-footer");
		const theme = get("theme-toggle");
		const inNav = nav.contains(focused) || footer.contains(focused);
		const details = focused.closest(".admin-disclosure");
		closeDrawer(false);
		closeDisclosure();
		if (compact.matches) {
			document.querySelector(".admin-drawer-links").append(nav, footer);
			drawerToggle.before(theme);
		} else {
			sidebar.append(nav, footer);
			document.querySelector(".admin-bar").append(theme);
		}
		for (const details of content.querySelectorAll(".admin-disclosure")) { details.open = !compact.matches; }
		if (inNav) {
			(compact.matches ? drawerToggle : focused).focus();
		} else if (focused === theme || focused === drawerClose || focused === drawerToggle) {
			theme.focus();
		} else if (details) {
			const target = compact.matches ? details.firstElementChild : details.querySelector("button, select");
			target?.focus();
		}
	}

	bindDialog(drawer, closeDrawer);
	drawerClose.addEventListener("click", () => closeDrawer());
	drawerToggle.addEventListener("click", () => {
		closeDisclosure();
		showDialog(drawer);
		drawerToggle.setAttribute("aria-expanded", "true");
		(nav.querySelector('[aria-current="page"]') || drawerClose).focus();
	});
	compact.addEventListener("change", syncCompactLayout);
	syncCompactLayout();

	document.addEventListener("click", event => {
		if (openDisclosure && !openDisclosure.contains(event.target)) {
			closeDisclosure(openDisclosure.contains(document.activeElement));
		}
		const anchor = event.target.closest("a[href]");
		if (!anchor || !me || event.defaultPrevented || event.button !== 0 ||
			event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || anchor.target || anchor.hasAttribute("download")) { return; }
		if (anchor.origin !== location.origin || !Object.hasOwn(pages, anchor.pathname) || anchor.hash) { return; }
		event.preventDefault();
		const next = anchor.pathname + anchor.search;
		if (next === routeKey()) {
			closeDrawer(false);
			title.focus({ preventScroll: true });
			return;
		}
		history.pushState(null, "", next);
		void renderRoute(true);
	});
	document.addEventListener("keydown", event => {
		if (event.key !== "Escape" || !openDisclosure) { return; }
		event.preventDefault();
		closeDisclosure(openDisclosure.contains(document.activeElement));
	});

	document.addEventListener("DOMContentLoaded", async () => {
		await session.load();
		void renderRoute();
	});
	window.addEventListener("popstate", () => { void renderRoute(true); });
	window.addEventListener("pagehide", clearPage);
	window.addEventListener("pageshow", event => {
		if (event.persisted) { void renderRoute(); }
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
		current.clearTemporaryPassword?.();
		current.clearConfirmation?.();
		dialogBody.replaceChildren();
		dialogClose.disabled = false;
		const trigger = current.trigger?.getClientRects().length ? current.trigger : title;
		hideDialog(dialog, trigger);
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

	function temporaryPasswordField() {
		const password = input("temporary_password", "password", { required: true, autocomplete: "new-password" });
		const group = node("div", "admin-password-field");
		const hint = node("p", "field-hint", "The user must change this temporary password at first sign-in.");
		hint.id = "admin-temporary-password-hint";
		password.setAttribute("aria-describedby", hint.id);
		password.id = "admin-temporary-password";
		const feedback = node("p", "muted admin-password-feedback");
		feedback.setAttribute("role", "status");
		let revision = 0;
		const generate = button("Generate password", () => {
			// Sixteen independent random bytes give 128 bits of entropy. Hex
			// encoding preserves every bit and meets the server password policy.
			const bytes = crypto.getRandomValues(new Uint8Array(16));
			password.value = Array.from(bytes, value => value.toString(16).padStart(2, "0")).join("");
			bytes.fill(0);
			hide();
			feedback.textContent = "Password generated.";
		});
		const reveal = button("Show password", () => {
			const visible = password.type === "password";
			password.type = visible ? "text" : "password";
			reveal.textContent = visible ? "Hide password" : "Show password";
		});
		reveal.setAttribute("aria-controls", password.id);
		const copy = button("Copy password", async () => {
			const attempt = ++revision;
			let copied = false;
			try {
				await navigator.clipboard.writeText(password.value);
				copied = true;
			} catch { /* Clipboard permission or secure context unavailable. */ }
			if (attempt === revision && password.isConnected) {
				feedback.textContent = copied ? "Password copied." : "Clipboard unavailable. Show and copy the password manually.";
			}
		});
		function update() {
			revision++;
			feedback.textContent = "";
			reveal.disabled = copy.disabled = !password.value;
		}
		function hide() {
			password.type = "password";
			reveal.textContent = "Show password";
			update();
		}
		password.addEventListener("input", update);
		const controls = node("div", "admin-password-actions");
		controls.append(generate, reveal, copy);
		group.append(field("Temporary password", password), controls, hint, feedback);
		update();
		return { group, password, hide, clear: () => { password.value = ""; hide(); } };
	}

	function usersPage(lifetime) {
		const form = accountFilters();
		content.append(form);
		toolbar.prepend(withIcon(button("Create account", event => editAccount(event.currentTarget, null), "btn btn-primary"), "user-round"));
		return pager(content, "Accounts", "/users", form, (data, results) => {
			results.replaceChildren(dataTable("Accounts", ["Email", "Role", "Status", "Quota", "Actions"], data.items.map(item => {
                if (item.deletion_started_at) {
                    return [item.email, role(item.role), accountStatus(item), byteMetric(item.quota_bytes, true), "—"];
                }
                const links = node("div", "admin-row-actions");
				const trigger = withIcon(node("summary", "icon-btn"), "ellipsis");
				trigger.setAttribute("aria-label", "Actions for " + item.email);
				links.append(
					withIcon(button("Edit", event => {
						const opener = compact.matches ? trigger : event.currentTarget;
						closeDisclosure();
						editAccount(opener, item);
					}, "btn btn-ghost"), "pencil"),
					withIcon(link("Security", "/admin/security?" + new URLSearchParams({ account_id: item.id }), "btn btn-ghost"), "shield-check"),
				);
                if (item.id !== me.id) {
                    links.append(button("Delete account", event => {
                        const opener = compact.matches ? trigger : event.currentTarget;
                        closeDisclosure();
                        deleteAccount(opener, item);
                    }, "btn btn-secondary admin-danger-action"));
                }
                return [item.email, role(item.role), accountStatus(item), byteMetric(item.quota_bytes, true), disclosure("admin-row-menu", trigger, links)];
			}), "No matching accounts.", true));
		}, lifetime);
	}

	function editAccount(trigger, account) {
		const form = node("form", "admin-dialog-form");
		const email = input("email", "email", { required: true, maxLength: 254, value: account?.email ?? "" });
		const accessRole = select("role", [["user", "User"], ["admin", "Administrator"]]);
		accessRole.value = account?.role ?? "user";
		const blocked = select("blocked", [["false", "Active"], ["true", "Blocked"]]);
		blocked.value = String(Boolean(account?.blocked_at));
		const temporary = account ? null : temporaryPasswordField();
		const quotaMode = select("quota_mode", [
			["", account ? "Keep current · " + quotaLabel(account.quota_bytes) : "Instance default"],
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
		const identity = node("div", account ? "admin-field-pair" : "");
		identity.append(field("Role", accessRole));
		if (account) { identity.append(field("Status", blocked)); }
		const capacity = node("div", "admin-field-pair");
		capacity.append(field("Storage quota", quotaMode), limitField);
		form.append(field("Email", email), identity);
		if (temporary) { form.append(temporary.group); }
		if (account?.password_change_required) { form.append(node("p", "field-hint", "Password change required")); }
		form.append(capacity, error,
			formActions(button("Cancel", () => closeEditor()), submitButton("Continue")));
		const label = account ? "Edit account" : "Create account";
		const description = account?.email ?? "The user will choose a new password at first sign-in.";
		const targetID = account?.id ?? crypto.randomUUID();
		editor = { form, trigger, clearTemporaryPassword: temporary?.clear, hideTemporaryPassword: temporary?.hide,
			restore: () => editorStep(label, description, form, email) };
		form.addEventListener("submit", event => {
			event.preventDefault();
			const values = {};
			if (!account || email.value.trim() !== account.email) { values.email = email.value.trim(); }
			if (!account || accessRole.value !== account.role) { values.role = accessRole.value; }
			if (account && blocked.value !== String(Boolean(account.blocked_at))) { values.blocked = blocked.value === "true"; }
			if (quotaMode.value === "unlimited") { values.quota_bytes = null; }
			if (quotaMode.value === "limited") {
				if (BigInt(limit.value) > 9223372036854775807n) {
					alertAt(error, "Enter a quota between 0 and 9223372036854775807 bytes.", "error");
					limit.focus();
					return;
				}
				values.quota_bytes = limit.value;
			}
			if (temporary) { values.temporary_password = temporary.password.value; }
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
		const manage = node("section", "admin-panel admin-manage");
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
				refreshPicker = pager(picker, "Matching accounts", "/users", form, (data, results) => {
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
		const heading = node("h2", "admin-section-title", "Manage account security");
		manage.append(heading, actionRow, picker);
		content.append(head, manage, status, selected);
		const refreshSummary = summary("/security", data => {
			const strip = node("div", "admin-summary admin-summary-two");
			strip.append(summaryGroup("Two-factor authentication", [
				["Enabled accounts", counter(data.totp, "enabled")], ["Disabled accounts", counter(data.totp, "disabled")],
				["Active admins without TOTP", counter(data.totp, "active_admins_disabled")],
			], { icon: "shield-check" }),
			summaryGroup("Session health", [
				["Active sessions", counter(data.sessions, "active_families")], ["Sessions with MFA", counter(data.sessions, "mfa_families")],
				["Pending password changes", counter(data.accounts, "password_change_required")],
			], { icon: "key-round" }));
			return [strip];
		}, lifetime, head);

		lifetime.addEventListener("abort", () => selection?.abort(), { once: true });
		async function selectAccount(id, focus = false) {
			selection?.abort();
			const signal = (selection = new AbortController()).signal;
			target = id;
			selected.replaceChildren();
			// A selected account may be bookmarked without retaining any credentials.
			history.replaceState(null, "", "/admin/security?" + new URLSearchParams({ account_id: id }));
			activeRoute = routeKey();
			alertAt(status, "Loading account…");
			try {
				const account = await read("/users/" + id, signal);
				const subject = node("section", "admin-panel admin-manage");
				const accountTitle = node("h2", "admin-section-title", account.email ?? account.id);
				accountTitle.tabIndex = -1;
                if (account.deletion_started_at) {
                    subject.append(accountTitle, accountStatus(account));
                    selected.append(subject);
                    alertAt(status, "");
                    if (focus) { accountTitle.focus(); }
                    return;
                }
                const detail = node("p", "muted", account.totp_enabled ? "TOTP enabled" : "TOTP disabled");
				const controls = node("div", "admin-account-actions");
				const revokeAll = button("Revoke all sessions", event => revoke(event.currentTarget, account), "btn btn-secondary admin-danger-action");
				controls.append(
					button("Reset password", event => resetPassword(event.currentTarget, account), "btn btn-secondary admin-danger-action"),
					revokeAll,
				);
				alertAt(status, "");
				subject.append(accountTitle, accountStatus(account), detail, controls);
				selected.append(subject);
				pager(selected, "Active sessions", "/users/" + id + "/sessions", node("form"), (data, results, cursorTrail) => {
					if (cursorTrail.length === 1) { revokeAll.disabled = !(data.items.length || data.next_cursor); }
					results.replaceChildren(dataTable("Active sessions", ["Session", "Last issued", "Refresh expires", "Session expires", "Actions"], data.items.map(item => [
						node("code", "admin-id", item.family_id), date(item.last_issued_at), date(item.refresh_expires_at),
						date(item.family_expires_at), button("Revoke", event => revoke(event.currentTarget, account, item.family_id), "btn btn-secondary admin-danger-action"),
					]), "No active sessions."));
				}, signal);
				if (focus) { accountTitle.focus(); }
			} catch (error) {
				if (!signal.aborted && error.name !== "AbortError") { alertAt(status, error.message, "error"); }
			}
		}

		const requested = new URLSearchParams(location.search).get("account_id");
		if (uuid.test(requested)) { void selectAccount(requested); }
		else if (requested !== null) { alertAt(status, "Enter a valid account ID.", "error"); }
		return () => {
			void refreshSummary();
			if (target) { void selectAccount(target); }
			if (!picker.hidden) { refreshPicker?.(); }
		};
	}

	function resetPassword(trigger, account) {
		const form = node("form", "admin-dialog-form");
		const temporary = temporaryPasswordField();
		form.append(temporary.group, formActions(button("Cancel", () => closeEditor()), submitButton("Continue")));
		editor = {
			form, trigger, clearTemporaryPassword: temporary.clear, hideTemporaryPassword: temporary.hide,
			restore: () => editorStep("Reset password", account.email + " will be signed out and must choose a new password.", form, temporary.password),
		};
		form.addEventListener("submit", event => {
			event.preventDefault();
			confirmOperation("reset_password", account.id, { temporary_password: temporary.password.value }, account.email);
		});
		editor.restore();
	}

	function deleteAccount(trigger, account) {
        if (account.id === me.id || account.deletion_started_at) { return; }
        editor = { trigger };
        confirmOperation("delete_user", account.id, {}, account.email);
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
		if (Object.hasOwn(values, "quota_bytes")) { changes.push("Quota → " + quotaLabel(values.quota_bytes)); }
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
        case "delete_user": return sendOnce(path, "DELETE", values, epoch, confirmation);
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
		editor.clearTemporaryPassword?.();
		editor.clearConfirmation?.();
		editor.form = editor.restore = editor.clearTemporaryPassword = editor.hideTemporaryPassword = editor.clearConfirmation = null;
		editorStep("Check operation outcome", validID ? "Operation ID" : "The server did not return an operation ID.", details);
		alertAt(pageStatus, message, "error");
		if (validID) { pageStatus.append(node("code", "admin-id admin-confirmation-id", operationID)); }
		pageStatus.append(audit());
	}

	function confirmOperation(action, targetID, values, email, familyID) {
		const current = editor;
		current.hideTemporaryPassword?.();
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
		setup.addEventListener("click", event => {
			if (current.busy) { event.preventDefault(); }
		});
		const pending = node("p", "muted admin-pending", "Confirming…");
		pending.setAttribute("role", "status");
		pending.hidden = true;
		const back = button(current.restore ? "Back" : "Cancel", () => {
			form.reset();
			current.clearConfirmation();
			current.clearConfirmation = null;
			if (current.restore) { current.restore(); }
			else { closeEditor(); }
		});
		const submit = submitButton("Confirm " + actions[action].toLowerCase());
		current.clearConfirmation = () => {
			delete values.temporary_password;
			password.value = otp.value = "";
		};
		if (action === "delete_user" || action === "reset_password" || action === "revoke_session" || action === "revoke_sessions" || values.blocked) {
			submit.classList.add("btn-danger");
		}
		if (action === "delete_user") {
            form.append(node("p", "field-hint", "This permanently removes the account’s access, files, trash and shares. Cleanup continues in the background. The email becomes available after cleanup. Historical audit, upload journal and backup records remain."));
        }
        form.append(field("Current password", password), field("Six-digit authenticator code", otp),
			error, setup, pending, formActions(back, submit));

		form.addEventListener("submit", async event => {
			event.preventDefault();
			if (current.busy) { return; }
			current.busy = dialogClose.disabled = back.disabled = submit.disabled = true;
			password.readOnly = otp.readOnly = true;
			pending.hidden = false;
			setup.tabIndex = -1;
			setup.setAttribute("aria-disabled", "true");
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
					alertAt(pageStatus, action === "delete_user" ? "Account deletion accepted. Cleanup continues in the background." : "Operation completed.", "success");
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
					pending.hidden = true;
					setup.removeAttribute("tabindex");
					setup.removeAttribute("aria-disabled");
				}
			}
		});
		editorStep(action === "delete_user" ? "Delete account" : "Confirm administrator action", operationDescription(action, email, values, familyID), form, password);
	}
})();
