"use strict";

const catalogTitles = { starred: "Starred", search: "Search results", trash: "Trash", shares: "Public links" };
const catalogEmpty = { starred: "Star files or folders in My Drive to find them here.", search: "No matching files or folders.", trash: "Trash is empty.", shares: "No active public links." };
let catalog = null;
let searchTimer;
let trashAction = null;
let trashWatch = null;
const trashSelectionLimit = 100;
const catalogDates = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" });

function catalogTime(label, value) {
	const date = value ? new Date(value) : null;
	const valid = date && Number.isFinite(date.getTime());
	const time = document.createElement(valid ? "time" : "span");
	time.textContent = `${label} ${valid ? catalogDates.format(date) : "Unknown"}`;
	if (valid) { time.dateTime = time.title = date.toISOString(); }
	return time;
}

function showCatalog(view, query = "", debounce = false, options = catalog?.options) {
	clearTimeout(searchTimer);
	if (view !== "files") {
		document.getElementById("directory-create").open = false;
		closeItemMenu();
		cancelDirectoryDrag();
	}
	const starred = view === "starred";
	thumbnailObserver?.clear("search");
	thumbnailObserver?.setVisible(starred ? "files" : view);
	catalog?.controller.abort();
	catalog = Object.hasOwn(catalogTitles, view) ? {
		view, query, controller: new AbortController(), epoch: session.read()?.epoch,
		seen: new Set(), cursor: null, loading: false, loaded: false, ready: !debounce,
	} : null;
	if (view === "trash") {
		catalog.trash = new Map();
		catalog.selected = new Set();
	}
	if (view === "search") {
		catalog.entries = [];
		catalog.options = options;
	}
	document.getElementById("search-layout").hidden = view !== "search";
	showFilterSummary(catalog?.options);
	prepareStarred(view);
	resetSelectionWorkspace(view, query);
	const panel = document.getElementById("catalog-panel");
	panel.hidden = !catalog || starred;
	panel.classList.toggle("search-results", view === "search");
	panel.classList.toggle("trash-catalog", view === "trash");
	panel.classList.toggle("shares-catalog", view === "shares");
	document.getElementById("file-browser").hidden = view !== "files" && !starred;
	document.getElementById("home-panel").hidden = view !== "home";
	document.getElementById("trash-quota").hidden = view !== "trash";
	document.getElementById("trash-actions").hidden = true;
	document.getElementById("search-count").hidden = true;
	document.getElementById("trash-cleanup").hidden = true;
	if (view) {
		for (const control of document.querySelectorAll("[data-catalog-view]")) {
			if (control.dataset.catalogView === (view === "search" ? baseView : view)) { control.setAttribute("aria-current", "page"); }
			else { control.removeAttribute("aria-current"); }
		}
	}
	if (view !== "search") { document.getElementById("global-search").value = ""; }
	const list = document.getElementById("catalog-results");
	list.replaceChildren();
	if (!catalog) { return; }
	document.getElementById("catalog-heading").textContent = catalogTitles[view];
	document.getElementById("catalog-more").hidden = true;
	if (view === "trash") { watchTrash(); }
	setCatalogFeedback("Loading…", false, true);
	if (debounce) {
		const request = catalog;
		searchTimer = setTimeout(() => {
			if (!currentCatalog(request)) { return; }
			request.ready = true;
			void loadCatalogResults(request);
		}, 250);
	} else {
		void loadCatalogResults(catalog);
	}
}

function currentCatalog(request) {
	return catalog === request && !request.controller.signal.aborted && session.read()?.epoch === request.epoch;
}

function setCatalogFeedback(message, error = false, busy = false) {
	const feedback = document.getElementById(catalog?.view === "starred" ? "starred-feedback" : "catalog-feedback");
	feedback.textContent = message;
	feedback.hidden = !message;
	feedback.classList.toggle("error", error);
	feedback.classList.toggle("is-empty", Boolean(message) && !error && !busy);
	document.getElementById(catalog?.view === "starred" ? "file-browser" : "catalog-results").setAttribute("aria-busy", String(busy));
}

async function loadCatalogResults(request) {
	if (!request || !request.ready || request.loading || (request.loaded && !request.cursor)) { return; }
	const starred = request.view === "starred";
	const more = document.getElementById(starred ? "starred-more" : "catalog-more");
	const list = document.getElementById("catalog-results");
	const moveFocus = document.activeElement === more;
	const params = new URLSearchParams(request.options?.params);
	if (request.query) { params.set("q", request.query); }
	if (request.cursor) { params.set("cursor", request.cursor); }
	request.loading = true;
	more.disabled = true;
	setCatalogFeedback("Loading…", false, true);
	try {
		const response = await api(`/api/v1/${request.view}?${params}`, { signal: request.controller.signal });
		if (!currentCatalog(request)) { return; }
		if (!response.ok) { throw new Error(errorMessage(response.data)); }
		if (!Array.isArray(response.data?.items)) { throw new Error("Invalid list response"); }
		let firstNew;
		const page = [];
		const rows = document.createDocumentFragment();
		for (const item of response.data.items) {
			const key = `${item.kind || "share"}:${item.id}`;
			if (request.seen.has(key)) { continue; }
			request.seen.add(key);
			if (starred) { page.push(item); continue; }
			const row = catalogRow(request, item);
			rows.appendChild(row);
			firstNew ||= row;
		}
		list.appendChild(rows);
		request.loaded = true;
		request.cursor = response.data.next_cursor || null;
		more.textContent = "Show more";
		more.hidden = !request.cursor;
		if (starred) { firstNew = appendStarred(request, page); }
		setCatalogFeedback(request.seen.size ? "" : catalogEmpty[request.view]);
		if (request.view === "search") {
			rebuildOrder();
			const count = document.getElementById("search-count");
			const shown = request.seen.size;
			count.textContent = request.cursor ? `${shown} loaded · More results available`
				: `${shown} ${shown === 1 ? "result" : "results"}`;
			count.hidden = false;
		} else if (request.view === "trash") {
			updateTrashControls(request);
			if (response.data.items.some((item) => item.purging)) { watchTrash(); }
		}
		if (moveFocus && (document.activeElement === more || document.activeElement === document.body)) {
			(firstNew?.querySelector("button, input") || currentViewHeading()).focus();
		}
	} catch (error) {
		if (!currentCatalog(request)) { return; }
		more.textContent = "Retry";
		more.hidden = false;
		setCatalogFeedback(`Could not load ${catalogTitles[request.view].toLowerCase()}. ${errorMessage(error)}`, true);
	} finally {
		if (currentCatalog(request)) {
			request.loading = false;
			more.disabled = false;
			if (moveFocus && !more.hidden && document.activeElement === document.body) { more.focus(); }
		}
	}
}

function catalogButton(label, className, action) {
	const button = document.createElement("button");
	button.type = "button";
	button.className = className;
	button.textContent = label;
	button.addEventListener("click", () => action(button));
	return button;
}

function catalogRow(request, item) {
	const { view } = request;
	const row = document.createElement("li");
	row.className = "catalog-row";
	const icon = document.createElement("span");
	const visual = item.kind === "folder" ? { icon: "folder-closed", cls: "icon-folder", label: "Folder" } : fileVisual(item);
	icon.className = view === "shares" ? "catalog-icon" : `catalog-icon ${visual.cls}`;
	icon.innerHTML = iconMarkup(view === "shares" ? "link-2" : visual.icon);
	const detail = document.createElement("div");
	detail.className = "catalog-row-detail";
	const name = document.createElement("p");
	name.className = "catalog-row-name";
	name.textContent = name.title = item.name || item.file_name;
	const meta = document.createElement("p");
	meta.className = "catalog-row-meta";
	row.append(icon, detail);
	detail.append(name, meta);

	if (view === "search") {
		if (item.kind === "file") { thumbnailObserver?.watch(row, item, "search"); }
		const path = `/${item.kind}s/${item.id}`;
		const open = document.createElement("button");
		open.type = "button";
		open.className = "catalog-row-name";
		open.textContent = item.name;
		open.setAttribute("aria-pressed", "false");
		const entry = { item, kind: item.kind, key: moveKey(item.kind, item.id), card: row, control: open };
		request.entries.push(entry);
		cardEntries.set(row, entry);
		open.dataset.objectPath = path;
		if (item.kind === "file" && item.path?.endsWith(`/${item.name}`)) {
			open.dataset.fileLocation = `${driveTitle}${item.path.slice(0, -(item.name.length + 1))}`;
		}
		open.title = item.name;
		name.replaceWith(open);
		showStarIndicator(entry);
		const size = item.kind === "file" ? fileSize(item) : null;
		meta.textContent = [visual.label, size?.text, item.path].filter(Boolean).join(" · ");
		if (size?.exact) {
			const exact = document.createElement("span");
			exact.className = "file-size-exact";
			exact.textContent = size.exact;
			meta.append(exact);
		}
		const filters = request.options?.params;
		if (filters?.sort === "modified" || filters?.modified_from || filters?.modified_before) {
			const time = catalogTime("Modified", item.modified_at);
			time.className = "field-hint";
			detail.append(time);
		}
		if (item.duplicate_name) {
			const identity = document.createElement("p");
			identity.className = "catalog-row-meta";
			identity.textContent = `Added ${new Date(item.created_at).toLocaleString()} · ID ${item.id.slice(0, 8)}`;
			identity.title = `File ID ${item.id}`;
			detail.append(identity);
			open.setAttribute("aria-label", `${item.name}, file ID ${item.id.slice(0, 8)}`);
		}
		const parent = item.parent_id ? `/folders/${item.parent_id}` : "/files";
		const folder = catalogButton("Open containing folder", "btn btn-secondary", (trigger) => navigateTo(parent, { trigger }));
		folder.setAttribute("aria-label", `Open containing folder for ${item.name}`);
		appendCatalogActions(row, folder);
	} else if (view === "trash") {
		renderTrashActions(request, item, row, meta, visual.label);
	} else {
		meta.classList.add("catalog-facts");
		const status = document.createElement("span");
		status.textContent = "Active";
		meta.append(status, catalogTime("Expires", item.expires_at), catalogTime("Created", item.created_at));
		const revoke = catalogButton("Revoke", "btn btn-secondary catalog-destructive", (trigger) =>
			openItemDialog("revoke", { item: { ...item, name: item.file_name }, kind: "link", trigger }));
		revoke.setAttribute("aria-label", `Revoke link for ${item.file_name}`);
		appendCatalogActions(row, revoke);
	}
	return row;
}

function appendCatalogActions(row, ...actions) {
	const container = document.createElement("div");
	container.className = "catalog-actions catalog-row-actions";
	container.append(...actions);
	row.append(container);
}

function renderTrashActions(request, item, row, meta, label) {
	const key = `${item.kind}:${item.id}`;
	const size = item.kind === "file" ? fileSize(item) : null;
	meta.classList.add("catalog-path");
	meta.textContent = meta.title = item.original_path;
	const dates = document.createElement("p");
	dates.className = "catalog-row-meta catalog-facts";
	const details = document.createElement("span");
	details.textContent = [label, size?.text].filter(Boolean).join(" · ");
	dates.append(details, catalogTime("Deleted", item.deleted_at));
	if (!item.purging) {
		const retention = item.restorable ? catalogTime("Retained until", item.expires_at) : document.createElement("span");
		if (!item.restorable) { retention.textContent = "Retention ended"; }
		retention.className = "catalog-retention";
		dates.append(retention);
	}
	meta.after(dates);
	if (size?.exact) {
		const exact = document.createElement("p");
		exact.className = "catalog-row-meta";
		exact.textContent = size.exact;
		dates.after(exact);
	}
	const entry = { item, row, check: null };
	request.trash.set(key, entry);
	if (item.purging) {
		markTrashCleaning(request, entry);
		return;
	}

	const select = document.createElement("label");
	select.className = "catalog-check";
	const check = document.createElement("input");
	check.type = "checkbox";
	check.setAttribute("aria-label", `Select ${item.name}`);
	select.append(check);
	row.prepend(select);
	entry.check = check;
	check.addEventListener("change", () => {
		if (check.checked && request.selected.size === trashSelectionLimit) {
			check.checked = false;
			showStatus(`Select up to ${trashSelectionLimit} items at a time.`, true);
			return;
		}
		if (check.checked) { request.selected.add(key); }
		else { request.selected.delete(key); }
		updateTrashControls(request);
	});

	const purge = catalogButton("Delete permanently", "btn btn-secondary catalog-destructive", (trigger) => openTrashDialog([item], trigger));
	purge.setAttribute("aria-label", `Delete permanently: ${item.name}`);
	if (!item.restorable) {
		appendCatalogActions(row, purge);
		return;
	}
	const restore = catalogButton("Restore", "btn btn-secondary", (trigger) =>
		openItemDialog("restore", { item, kind: item.kind, trigger }));
	restore.setAttribute("aria-label", `Restore ${item.name}`);
	appendCatalogActions(row, restore, purge);
}

function markTrashCleaning(request, entry) {
	const { item, row, check } = entry;
	item.purging = true;
	request.selected.delete(`${item.kind}:${item.id}`);
	check?.closest(".catalog-check").remove();
	entry.check = null;
	row.querySelector(".catalog-row-actions")?.remove();
	row.querySelector(".catalog-retention")?.remove();
	const status = document.createElement("span");
	status.className = "catalog-progress";
	status.textContent = "Cleaning up";
	appendCatalogActions(row, status);
}

function canRestoreGroup(request) {
	return request?.selected.size > 1 && request.selected.size <= trashSelectionLimit &&
		[...request.selected].every(key => {
			const item = request.trash.get(key)?.item;
			return item?.kind === "file" && item.independent && item.deleted_at && item.restorable && !item.purging;
		});
}

function updateTrashControls(request) {
	let selectable = 0;
	for (const { check } of request.trash.values()) {
		if (check) { selectable++; }
	}
	const selected = request.selected.size;
	const hasItems = request.trash.size > 0;
	const batch = document.getElementById("trash-delete-selected");
	if ((!hasItems && document.getElementById("trash-actions").contains(document.activeElement)) ||
		(selected === 0 && document.activeElement === batch)) {
		focusCurrentView();
	}
	document.getElementById("trash-actions").hidden = !hasItems;
	const all = document.getElementById("trash-select-all");
	all.disabled = !selectable;
	const allSelected = selected > 0 && selected === Math.min(selectable, trashSelectionLimit);
	all.textContent = allSelected ? "Clear selection" : "Select loaded";
	all.setAttribute("aria-pressed", String(allSelected));
	const restore = document.getElementById("trash-restore-selected");
	restore.hidden = !canRestoreGroup(request);
	restore.textContent = `Restore (${selected})`;
	batch.hidden = selected === 0;
	batch.textContent = `Delete permanently (${selected})`;
	document.getElementById("trash-empty").disabled = !selectable && !request.cursor;
}

function openTrashDialog(items, trigger) {
	trashAction = { items, trigger, epoch: session.read()?.epoch, saving: false };
	const single = items?.length === 1;
	const title = document.getElementById("trash-dialog-title");
	title.textContent = !items ? "Empty Trash?" : single ? `Delete ${items[0].kind} permanently?` : `Delete ${items.length} items permanently?`;
	const name = document.getElementById("trash-dialog-item");
	name.textContent = name.title = single ? items[0].name : "";
	name.hidden = !single;
	document.getElementById("trash-dialog-description").textContent = !items
		? "This permanently deletes all items in Trash. They can no longer be restored."
		: items.some((item) => item.kind === "folder")
		? "This permanently deletes the selected items and all their deleted contents. They can no longer be restored."
		: "These items can no longer be restored.";
	const confirm = document.getElementById("trash-confirm");
	confirm.textContent = items ? "Delete permanently" : "Empty Trash";
	confirm.disabled = false;
	document.getElementById("trash-error").hidden = true;
	document.getElementById("trash-form").setAttribute("aria-busy", "false");
	showDialog(document.getElementById("trash-dialog"));
	document.getElementById("trash-cancel").focus();
}

function closeTrashDialog() {
	const trigger = trashAction?.trigger;
	trashAction = null;
	hideDialog(document.getElementById("trash-dialog"), trigger);
}

async function submitTrashPurge(event) {
	event.preventDefault();
	const action = trashAction;
	if (!action || action.saving || batchBusy() || session.read()?.epoch !== action.epoch) { return; }
	const submit = document.getElementById("trash-confirm");
	const error = document.getElementById("trash-error");
	activeBatch = action;
	action.saving = true;
	event.currentTarget.setAttribute("aria-busy", "true");
	submit.disabled = true;
	error.hidden = true;
	document.getElementById("trash-cancel").focus();
	const body = action.items && JSON.stringify({ items: action.items.map(({ id, kind }) => ({ id, kind })) });
	const visible = catalog?.view === "trash" ? catalog : null;
	const targets = action.items ?? [...visible?.trash.values() ?? []].map(({ item }) => item);
	try {
		const result = await api(body ? "/api/v1/trash/purge" : "/api/v1/trash/empty", { method: "POST", body });
		if (session.read()?.epoch !== action.epoch) { return; }
		if (!result.ok) { throw new Error(errorMessage(result.data)); }
		if (trashAction === action) { closeTrashDialog(); }
		const request = catalog?.view === "trash" ? catalog : null;
		for (const { kind, id } of targets) {
			const entry = request?.trash.get(`${kind}:${id}`);
			if (!entry || entry.item.purging) { continue; }
			if (entry.row.contains(document.activeElement)) { focusCurrentView(); }
			markTrashCleaning(request, entry);
		}
		if (request) {
			// A folder or the entire trash can include objects outside the loaded page.
			request.refreshAfterCleanup ||= !action.items || action.items.some(item => item.kind === "folder") || request !== visible;
			updateTrashControls(request);
		}
		watchTrash(true);
		showStatus(result.data?.queued > 0 ? "Permanent cleanup scheduled." : "No new items to clean up.");
	} catch (failure) {
		if (session.read()?.epoch !== action.epoch) { return; }
		const message = `Could not confirm permanent deletion. ${errorMessage(failure)}`;
		if (trashAction === action) {
			action.saving = false;
			submit.form.setAttribute("aria-busy", "false");
			submit.disabled = false;
			error.textContent = message;
			error.hidden = false;
		} else {
			showStatus(message, true);
		}
	} finally { activeBatch = null; }
	watchTrash();
}

function showTrashCleanup(pending) {
	if (catalog?.view !== "trash") { return; }
	const status = document.getElementById("trash-cleanup");
	status.textContent = pending ? "Permanent cleanup in progress. Storage usage updates when cleanup finishes." : "";
	status.hidden = !pending;
}

function watchTrash(refreshQuota = false) {
	const epoch = session.read()?.epoch;
	if (!epoch) { return; }
	if (trashWatch?.epoch === epoch && !refreshQuota) {
		showTrashCleanup(trashWatch.pending);
		return;
	}
	const pending = refreshQuota || (trashWatch?.epoch === epoch && trashWatch.pending);
	trashWatch?.controller.abort();
	const watch = { epoch, pending, failures: 0, refreshQuota, controller: new AbortController() };
	showTrashCleanup(pending);
	trashWatch = watch;
	void checkTrashCleanup(watch);
}

async function checkTrashCleanup(watch) {
	const active = () => trashWatch === watch && session.read()?.epoch === watch.epoch;
	if (!active()) { return; }
	const response = await api("/api/v1/trash/purge-status", { cache: "no-store", signal: watch.controller.signal }).catch(() => null);
	if (!active()) { return; }
	if (!response?.ok || typeof response.data?.pending !== "boolean") {
		// Avoid repeating failed status requests indefinitely.
		if (watch.pending && ++watch.failures <= 3) {
			setTimeout(() => checkTrashCleanup(watch), 5000);
		} else {
			trashWatch = null;
			if (watch.pending && catalog?.view === "trash") {
				document.getElementById("trash-cleanup").textContent = "Permanent cleanup status is unavailable.";
			}
		}
		return;
	}
	watch.failures = 0;
	const pending = response.data.pending;
	showTrashCleanup(pending);
	if (pending) {
		watch.pending = true;
		setTimeout(() => checkTrashCleanup(watch), 3000);
		return;
	}

	trashWatch = null;
	const request = catalog?.view === "trash" ? catalog : null;
	let removed = false;
	for (const [key, { item, row }] of request?.trash || []) {
		if (!item.purging) { continue; }
		if (row.contains(document.activeElement)) { focusCurrentView(); }
		request.trash.delete(key);
		removed = true;
		row.remove();
	}
	if (watch.pending || watch.refreshQuota || removed) { void loadProfile(); }
	if (!request) { return; }
	updateTrashControls(request);
	if (request.refreshAfterCleanup && !trashWatch) {
		showCatalog("trash");
	} else if (!request.trash.size && !request.cursor && !request.loading) {
		setCatalogFeedback(catalogEmpty.trash);
	}
}

function bindBeta5Catalog() {
	closeSearchDialog = bindAdvancedSearch();
	const input = document.getElementById("global-search");
	const search = (debounce) => {
		const term = input.value.trim();
		showRouteSearch(term, debounce, catalog?.options);
	};
	input.addEventListener("input", () => search(true));
	input.addEventListener("keydown", (event) => {
		if (event.key === "Escape" && catalog?.view === "search") {
			event.preventDefault();
			showRouteSearch("");
		}
	});
	document.getElementById("search-form").addEventListener("submit", (event) => {
		event.preventDefault();
		search(false);
	});
	for (const id of ["catalog-more", "starred-more"]) {
		document.getElementById(id).addEventListener("click", () => loadCatalogResults(catalog));
	}
	document.getElementById("trash-select-all").addEventListener("click", (event) => {
		const clear = event.currentTarget.getAttribute("aria-pressed") === "true";
		for (const [key, entry] of catalog.trash) {
			if (!entry.check) { continue; }
			entry.check.checked = !clear && (catalog.selected.has(key) || catalog.selected.size < trashSelectionLimit);
			if (entry.check.checked) { catalog.selected.add(key); }
			else { catalog.selected.delete(key); }
		}
		updateTrashControls(catalog);
	});
	document.getElementById("trash-restore-selected").addEventListener("click", event => {
		if (!canRestoreGroup(catalog) || batchBusy()) { return; }
		const batch = [...catalog.selected].map(key => ({ key, kind: "file", item: { ...catalog.trash.get(key).item } }));
		openItemDialog("restore", { batch, kind: "items", item: { name: "Trash" }, trigger: event.currentTarget });
	});
	document.getElementById("trash-delete-selected").addEventListener("click", (event) => {
		openTrashDialog([...catalog.selected].map((key) => catalog.trash.get(key).item), event.currentTarget);
	});
	document.getElementById("trash-empty").addEventListener("click", (event) => openTrashDialog(null, event.currentTarget));
	document.getElementById("trash-cancel").addEventListener("click", closeTrashDialog);
	document.getElementById("trash-form").addEventListener("submit", submitTrashPurge);
	bindDialog(document.getElementById("trash-dialog"), closeTrashDialog);
	for (const button of document.querySelectorAll("[data-catalog-view]")) {
		button.addEventListener("click", () => {
			closeSidebar();
			const view = button.dataset.catalogView;
			void navigateTo(view === "home" ? "/" : `/${view}`);
		});
	}
}
