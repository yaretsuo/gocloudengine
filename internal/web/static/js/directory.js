"use strict";

const directoryLayoutKey = "gce.directory.layout";
const compactSelection = matchMedia("(max-width: 767px)");
// The page arrays own the rendered entries. Only stable kind:id keys survive
// a layout change or a confirmed replacement of a listing.
const explorer = {
	workspaceKey: null, generation: 0, revision: 0, view: null,
	activeKey: null, anchorKey: null, loadedOrder: [], indexByKey: new Map(),
};

function loadedEntry(key) {
	return explorer.loadedOrder[explorer.indexByKey.get(key)];
}

function setActiveKey(key) {
	if (explorer.activeKey === key) { return; }
	loadedEntry(explorer.activeKey)?.card.classList.remove("is-active");
	explorer.activeKey = key;
	loadedEntry(key)?.card.classList.add("is-active");
}

function selectEntry(entry, selected) {
	if (selected) { selectedEntries.set(entry.key, entry); }
	else { selectedEntries.delete(entry.key); }
	entry.card.classList.toggle("is-selected", selected);
	entry.control.setAttribute("aria-pressed", String(selected));
}

function deselectAll() {
	for (const entry of selectedEntries.values()) { selectEntry(entry, false); }
}

function resetSelectionWorkspace(view, query = "") {
	const key = JSON.stringify([session.read()?.epoch, view, currentFolderId, query]);
	// Upload and New folder can request the already visible directory.
	if (view === "files" && key === explorer.workspaceKey) { return; }
	cancelMarquee();
	clearDirectorySelection();
	explorer.view = view;
	explorer.workspaceKey = key;
	explorer.generation++;
	rebuildOrder();
}

function rebuildOrder() {
	const { view } = explorer;
	const entries = view === "search" ? catalog.entries : [];
	if (view === "starred") {
		for (const group of [catalog.groups.folder, catalog.groups.file]) {
			for (const entry of group) { entries.push(entry); }
		}
	} else if (view === "files") {
		for (const kind of ["folder", "file"]) {
			const page = listings[kind];
			if (page?.folderId === currentFolderId && page.epoch === session.read()?.epoch) {
				for (const entry of page.entries) { entries.push(entry); }
			}
		}
	}
	explorer.loadedOrder = entries;
	explorer.indexByKey.clear();
	entries.forEach((entry, index) => explorer.indexByKey.set(entry.key, index));
	if (!loadedEntry(explorer.activeKey)) { explorer.activeKey = null; }
	if (!loadedEntry(explorer.anchorKey)) { explorer.anchorKey = null; }
	for (const key of selectedEntries.keys()) {
		if (!loadedEntry(key)) { selectedEntries.delete(key); }
	}
	updateDirectorySelection();
}

function listingChanged({ detail: { page, reset } }) {
	if (explorer.view !== "files") { return; }
	cancelMarquee();
	const { workspaceKey, generation, revision, activeKey, anchorKey } = explorer;
	if (reset) {
		// In-flight replacements are never actionable. Reapply only IDs that
		// reappear, and only if the user has not changed selection meanwhile.
		const keys = [...selectedEntries.values()].filter(entry => entry.kind === reset).map(entry => entry.key);
		page.restore = { workspaceKey, generation, revision, activeKey, anchorKey, keys };
		if (menuSelection?.batch) { closeItemMenu(); }
	}
	rebuildOrder();
	if (reset || !page.restore) { return; }
	const restore = page.restore;
	page.restore = null;
	if (!page.loaded || restore.workspaceKey !== workspaceKey || restore.generation !== generation ||
		restore.revision !== revision) { return; }
	for (const key of restore.keys) {
		const entry = loadedEntry(key);
		if (entry) { selectEntry(entry, true); }
	}
	if (loadedEntry(restore.activeKey)) { setActiveKey(restore.activeKey); }
	if (loadedEntry(restore.anchorKey)) { explorer.anchorKey = restore.anchorKey; }
	updateDirectorySelection();
}

function updateDirectorySelection() {
	// Keep the hint or toolbar in place while the marquee changes the cards.
	if (marquee?.geometry) { return; }
	const toggle = document.getElementById("selection-toggle");
	const hasItems = explorer.loadedOrder.length > 0;
	toggle.hidden = !hasItems && !selectionMode;
	toggle.setAttribute("aria-pressed", String(selectionMode));
	const count = selectedEntries.size;
	const search = explorer.view === "search";
	const starred = explorer.view === "starred";
	const more = search || starred ? catalog?.cursor : listings.folder?.cursor || listings.file?.cursor;
	const entries = [...selectedEntries.values()];
	const policy = batchPolicy(entries);
	const scope = [more && "Loaded items only", count > starLimit ? "Select up to 100 items" :
		count > copyLimit && entries.every(entry => entry.kind === "file") && "Copy up to 25 files"].filter(Boolean).join(" · ");
	const text = `${count} selected`;
	const announcement = count || selectionMode ? [text, scope].filter(Boolean).join(" · ") : "";
	const searchSelection = document.getElementById("search-selection");
	searchSelection.textContent = search ? announcement : "";
	document.getElementById("search-download").hidden = !search || !count || count > archiveLimit;
	document.getElementById("search-copy").hidden = !search || !policy.copy;
	if (search) { return; }
	const bar = document.getElementById("selection-bar");
	const active = document.activeElement;
	bar.hidden = count === 0;
	const countLabel = document.getElementById("selection-count");
	document.getElementById("selection-scope").textContent = scope;
	const hint = document.getElementById("selection-hint");
	hint.hidden = !hasItems || count > 0;
	hint.classList.toggle("selecting", selectionMode);
	if (countLabel.textContent !== announcement) { countLabel.textContent = announcement; }
	const total = document.getElementById("selection-total");
	if (total.textContent !== text) { total.textContent = text; }
	const singleFile = count === 1 && selectedEntries.values().next().value.kind === "file";
	document.getElementById("selection-share").hidden = !singleFile;
	document.getElementById("selection-download").hidden = !count || count > archiveLimit;
	document.getElementById("selection-rename").hidden = count !== 1;
	const overflow = document.getElementById("selection-overflow");
	document.getElementById("selection-move").hidden = !policy.move;
	document.getElementById("selection-delete").hidden = !policy.move;
	document.getElementById("selection-copy").hidden = !policy.copy;
	updateStarActions(bar, selectedStarTargets());
	overflow.hidden = !compactSelection.matches || !count || count > starLimit;
	const hidingOverflow = overflow.hidden && overflow.contains(active);
	if (overflow.hidden) { overflow.open = false; }
	const selectLoaded = document.getElementById("select-loaded");
	selectLoaded.hidden = !hasItems || !selectionMode;
	if ((active === selectLoaded && selectLoaded.hidden) || (bar.contains(active) && (bar.hidden || active.hidden || hidingOverflow))) {
		focusCurrentView(bar.hidden ? toggle : document.getElementById("clear-selection"));
	}
}

function clearDirectorySelection() {
	explorer.revision++;
	deselectAll();
	setActiveKey(null);
	explorer.anchorKey = null;
	selectionMode = false;
	updateDirectorySelection();
}

function selectLoadedCards() {
	explorer.revision++;
	if (!explorer.activeKey && explorer.loadedOrder.length) {
		const focused = targetEntry(document.activeElement);
		setActiveKey((focused || explorer.loadedOrder[0]).key);
	}
	for (const entry of explorer.loadedOrder) { selectEntry(entry, true); }
	updateDirectorySelection();
}

function selectItem(entry, extend, additive) {
	explorer.revision++;
	if (extend) {
		explorer.anchorKey ??= explorer.activeKey ?? entry.key;
		const a = explorer.indexByKey.get(explorer.anchorKey);
		const b = explorer.indexByKey.get(entry.key);
		if (!additive) { deselectAll(); }
		for (let i = Math.min(a, b); i <= Math.max(a, b); i++) { selectEntry(explorer.loadedOrder[i], true); }
	} else {
		if (!additive) { deselectAll(); }
		selectEntry(entry, !selectedEntries.has(entry.key));
		explorer.anchorKey = entry.key;
	}
	setActiveKey(entry.key);
	updateDirectorySelection();
}

function setDirectoryLayout(list, persist = false) {
	cancelMarquee();
	document.getElementById("file-browser").classList.toggle("view-list", list);
	document.getElementById("view-grid").setAttribute("aria-pressed", String(!list));
	document.getElementById("view-toggle").setAttribute("aria-pressed", String(list));
	document.getElementById("catalog-panel").classList.toggle("search-grid", !list);
	document.getElementById("search-grid").setAttribute("aria-pressed", String(!list));
	document.getElementById("search-list").setAttribute("aria-pressed", String(list));
	thumbnailObserver?.setLayout(!list);
	if (persist) {
		try { localStorage.setItem(directoryLayoutKey, list ? "list" : "grid"); } catch { /* unavailable */ }
	}
}

let activeBatch = null;
const copyLimit = 25;
const moveLimit = 100;

function batchBusy() {
	if (!activeBatch && !changingStars) { return false; }
	showStatus("Wait for the current operation to finish.", true);
	return true;
}

function batchPolicy(entries) {
	const n = entries.length;
	const drive = explorer.view === "files";
	const visible = drive || explorer.view === "starred";
	const move = n > 0 && n <= moveLimit && (drive || (visible && n === 1)) &&
		(!drive || entries.every(({ kind, item }) => (kind === "file" ? item.folder_id : item.parent_id) === currentFolderId));
	const copy = (visible || explorer.view === "search") && n > 0 && n <= copyLimit && entries.every(entry => entry.kind === "file");
	return { move, copy };
}

function snapshotBatch(entries) {
	return entries.map(({ key, kind, item }) => ({ key, kind, item: { ...item } }));
}

function openDirectoryBatch(mode, trigger, entries = [...selectedEntries.values()], dropPath) {
	if (batchBusy()) { return; }
	const policy = batchPolicy(entries);
	if (!(mode === "copy" ? policy.copy : policy.move)) {
		showStatus("Check the source folder and selection limit.", true);
		return;
	}
	const batch = snapshotBatch(entries);
	const name = catalogTitles[explorer.view] || folderPath.at(-1)?.name || driveTitle;
	const selection = batch.length === 1 ? batch[0] : { kind: "items", item: { name } };
	openItemDialog(mode, { ...selection, trigger, batch, dropPath });
}

function runDirectorySelectionAction(event) {
	if (marquee?.geometry) { return; }
	const button = event.target.closest("[data-selection-action]:not([hidden])");
	if (!button || !selectedEntries.size) { return; }
	const action = button.dataset.selectionAction;
	const overflow = button.closest("#selection-overflow");
	const trigger = overflow ? overflow.firstElementChild : button;
	if (overflow) { overflow.open = false; trigger.focus(); }
	if (action === "download") { return downloadEntries([...selectedEntries.values()]); }
	if (action === "star" || action === "unstar") { return changeStars(action, selectedStarTargets()); }
	if (selectedEntries.size > 1) {
		if (action === "move" || action === "delete" || action === "copy") { openDirectoryBatch(action, trigger); }
		return;
	}
	const entry = selectedEntries.values().next().value;
	runItemAction(action, { ...entry, trigger });
}

function bindSelectionOverflow() {
	const overflow = document.getElementById("selection-overflow");
	const summary = overflow.firstElementChild;
	const share = document.getElementById("selection-share");
	const download = document.getElementById("selection-download");
	const rename = document.getElementById("selection-rename");
	const secondary = [document.getElementById("selection-copy"), document.getElementById("selection-star"), document.getElementById("selection-unstar")];
	const move = document.getElementById("selection-move");
	const trash = document.getElementById("selection-delete");
	const sync = () => {
		const active = document.activeElement;
		overflow.open = false;
		if (compactSelection.matches) { overflow.lastElementChild.append(share, download, ...secondary, rename); }
		else { move.before(share, download); trash.before(...secondary, rename); }
		updateDirectorySelection();
		if ([share, download, ...secondary, rename].includes(active)) { focusCurrentView(compactSelection.matches ? summary : active); }
	};
	compactSelection.addEventListener("change", sync);
	sync();
	overflow.addEventListener("keydown", event => {
		if (event.key !== "Escape" || !overflow.open) { return; }
		event.preventDefault();
		overflow.open = false;
		summary.focus();
	});
	overflow.addEventListener("focusout", event => {
		if (!overflow.contains(event.relatedTarget) && event.relatedTarget) { overflow.open = false; }
	});
	document.addEventListener("pointerdown", event => {
		if (overflow.open && !overflow.contains(event.target)) { overflow.open = false; }
	});
}

function sourceHeaders(source) {
	return { "If-Source-Parent": source ?? "root" };
}

function batchRequest(action, entry, target) {
	const { kind, item } = entry;
	const path = `/api/v1/${kind}s/${encodeURIComponent(item.id)}`;
	switch (action.mode) {
	case "move":
		return moveItem(kind, item.id, target, action.source);
	case "delete":
		return api(path, { method: "DELETE", headers: sourceHeaders(action.source) });
	case "copy":
		return api(path + "/copy", { method: "POST", body: JSON.stringify({ destination_id: target }) });
	case "restore":
		return api(`/api/v1/trash/file/${encodeURIComponent(item.id)}/restore`, {
			method: "POST", body: JSON.stringify({ expected_deleted_at: item.deleted_at,
				destination_id: action.destination ? target : undefined }),
		});
	}
}

function batchFailure(response) {
	const code = response.data?.error?.code || response.code || "";
	if (code.startsWith("resource_") || ["quota_exceeded", "upload_capacity", "upload_unavailable", "copy_failed"].includes(code)) {
		return "stop";
	}
	if (response.status < 400 || response.status >= 500 || response.status === 408) { return "unknown"; }
	return [401, 403, 429].includes(response.status) ? "stop" : "continue";
}

async function submitDirectoryBatch(action) {
	const { mode, source, batch, epoch } = action;
	const target = action.destination?.id ?? null;
	if (batchBusy()) { return; }
	if (action.generation !== explorer.generation) {
		setItemError("The listing changed. Close this dialog and select the items again.");
		return;
	}
	if ((mode === "move" || mode === "copy") && !action.destination) { return; }
	if (mode === "move" && source === target) { return; }
	activeBatch = action;
	action.saving = true;
	updateItemDialog(action);
	const cancel = document.getElementById("item-cancel");
	const progress = document.getElementById("batch-progress");
	progress.hidden = false;
	cancel.textContent = "Stop after current item";
	cancel.focus();
	const errors = [];
	const completed = [];
	let rejected = 0, unknown = 0;
	const affected = new Set();
	try {
		for (const entry of batch) {
			if (action.stop || itemAction !== action || session.read()?.epoch !== epoch || explorer.generation !== action.generation) { break; }
			const { item, kind, key } = entry;
			progress.textContent = `${itemActionLabel[mode]} · ${completed.length + rejected + 1} of ${batch.length} · ${item.name}`;
			affected.add(kind);
			let response;
			try { response = await batchRequest(action, entry, target); }
			catch { /* A lost response is not evidence of rollback. */ }
			if (session.read()?.epoch !== epoch) { return; }
			if (response?.ok && (mode !== "copy" || (response.status === 201 && response.data?.id))) {
				completed.push(mode === "copy" ? response.data.name : item.name);
			} else {
				const decision = response ? batchFailure(response) : "unknown";
				if (decision !== "unknown") {
					rejected++;
					errors.push(`${item.name}: ${errorMessage(response.data)}`);
					if (decision === "stop") { break; }
					continue;
				}
				unknown++;
				errors.push(`${item.name}: Result unknown. Check the destination and current state before trying again.`);
			}
			if (mode !== "copy" && mode !== "restore" && action.generation === explorer.generation) {
				const selected = selectedEntries.get(key);
				if (selected) { selectEntry(selected, false); }
			}
			if (unknown) { break; }
		}
	} finally {
		activeBatch = null;
	}
	if (session.read()?.epoch !== epoch) { return; }
	const skipped = batch.length - completed.length - rejected - unknown;
	const verb = { move: "moved", delete: "sent to Trash", restore: "restored", copy: "copied" }[mode];
	const summary = [`${completed.length} of ${batch.length} ${verb}`, rejected && `${rejected} failed`, unknown && `${unknown} unknown`,
		skipped && `${skipped} not started`].filter(Boolean).join(" · ");

	if (itemAction === action && (errors.length || skipped)) {
		action.saving = false;
		action.complete = true;
		progress.hidden = true;
		document.getElementById("move-fields").hidden = true;
		document.getElementById("restore-location").hidden = true;
		document.getElementById("delete-description").hidden = true;
		updateItemDialog(action);
		cancel.textContent = "Done";
		if (action.destination) {
			document.getElementById("item-name").textContent = document.getElementById("move-path").textContent;
			document.getElementById("item-name").removeAttribute("title");
		}
		const details = [summary, ...errors];
		if (completed.length) { details.push("Completed · " + completed.join(", ")); }
		if (skipped) { details.push("Not started · " + batch.slice(-skipped).map(entry => entry.item.name).join(", ")); }
		setItemError(details.join("\n"));
	} else {
		if (itemAction === action) { closeItemDialog(); }
		showStatus(summary, Boolean(rejected || unknown || skipped));
	}
	if (mode === "delete" || mode === "restore") { thumbnailObserver?.invalidate(); }
	if (mode === "restore" && catalog?.view === "trash") { showCatalog("trash"); }
	if (mode === "copy" || mode === "delete") { void loadProfile(); }
	if (mode === "copy" && catalog?.view === "search") { showCatalog("search", catalog.query); }
	if (mode !== "restore" && catalog?.view === "starred") { showCatalog("starred"); }
	if (mode === "copy" && baseView === "files" && currentFolderId === target) {
		void reloadListing("file", target, true);
	} else if (mode !== "restore" && mode !== "copy" && directoryIsOpen()) {
		for (const kind of affected) { refreshAfterMove(kind, source, mode === "delete" ? source : target); }
	}
	if (unknown && mode !== "delete" && (mode !== "restore" || action.destination) &&
		(!directoryIsOpen() || currentFolderId !== target)) {
		// A bounded destination read never proves that an unseen copy rolled back.
		for (const kind of affected) {
			void requestListPage(kind, target, null).catch(() => {
				if (session.read()?.epoch === epoch) { showStatus("Could not refresh the destination. Result still unknown.", true); }
			});
		}
	}
	if (selectionMode && !selectedEntries.size) { clearDirectorySelection(); }
	else { updateDirectorySelection(); }
}

function targetEntry(target) {
	const entry = cardEntries.get(target.closest(".file-card, .catalog-row"));
	return entry && loadedEntry(entry.key) === entry && entry.control.contains(target) ? entry : null;
}

function openEntry(entry) {
	if (entry.kind === "folder") { openFolder(entry.item); }
	else { void navigateTo(`/files/${entry.item.id}`, { trigger: entry.control }); }
}

function contextForEntry(entry, point) {
	if (!selectedEntries.has(entry.key)) { selectItem(entry, false, false); }
	else { explorer.revision++; setActiveKey(entry.key); }
	openItemMenu(entry.card.querySelector('[data-action="menu"]'), entry, { trigger: entry.control, point });
}

// CSS Grid lays out each section independently. Visit just the rest of the
// current row and the adjacent row, even across differently sized grids.
function verticalNeighbor(index, step) {
	const entries = explorer.loadedOrder;
	const origin = entries[index].card.getBoundingClientRect();
	const center = origin.left + origin.width / 2;
	let best = index, distance = Infinity, row;
	for (let i = index + step; entries[i]; i += step) {
		const rect = entries[i].card.getBoundingClientRect();
		if (rect.top === origin.top) { continue; }
		row ??= rect.top;
		if (rect.top !== row) { break; }
		const delta = Math.abs(rect.left + rect.width / 2 - center);
		if (delta < distance) { distance = delta; best = i; }
	}
	return best;
}

function handleDirectoryShortcut(event) {
	const target = event.target;
	if (event.defaultPrevented || event.isComposing || event.altKey || !(target instanceof Element) ||
		target.closest("input, textarea, select, [contenteditable], [inert], dialog, [role=menu], details[open]") ||
		document.querySelector("dialog[open], .sidebar.is-open, #selection-overflow[open], #directory-create[open]") || menuSelection) { return; }
	const key = event.key, ctrl = event.ctrlKey || event.metaKey;
	const entry = targetEntry(target);
	if (!entry && target.closest("a, button, summary, [role=button], [role=textbox], [role=link]")) { return; }
	if (key === "/" && !ctrl) {
		const input = document.getElementById("global-search");
		if (!input.disabled) { event.preventDefault(); input.focus(); }
		return;
	}
	const drive = cardWorkspaceOpen();
	if ((!drive && explorer.view !== "search") || (target !== document.body && !target.closest("#drop-zone"))) { return; }
	if (key === "Escape" && (selectionMode || selectedEntries.size || explorer.activeKey)) {
		event.preventDefault();
		clearDirectorySelection();
		return;
	}
	if (ctrl && key.toLowerCase() === "a" && !event.shiftKey) {
		event.preventDefault();
		selectLoadedCards();
		return;
	}
	const order = explorer.loadedOrder;
	if (!order.length) { return; }
	const origin = entry || loadedEntry(explorer.activeKey);
	const index = origin ? explorer.indexByKey.get(origin.key) : -1;
	let next;
	switch (key) {
	case "Home": next = 0; break;
	case "End": next = order.length - 1; break;
	case "ArrowRight": next = index + 1; break;
	case "ArrowLeft": next = index - 1; break;
	case "ArrowUp":
	case "ArrowDown": {
		const step = key === "ArrowUp" ? -1 : 1;
		const grid = !document.getElementById("file-browser").classList.contains("view-list");
		next = grid && index >= 0 ? verticalNeighbor(index, step) : index + step;
		break;
	}
	}
	if (next !== undefined) {
		event.preventDefault();
		const destination = order[Math.max(0, Math.min(next, order.length - 1))];
		if (event.shiftKey) { explorer.anchorKey ??= origin?.key; }
		if (ctrl && !event.shiftKey) {
			explorer.revision++;
			setActiveKey(destination.key);
		} else { selectItem(destination, event.shiftKey, ctrl); }
		destination.control.focus();
		return;
	}
	if (!origin || ctrl) { return; }
	if (drive && (key === "ContextMenu" || (key === "F10" && event.shiftKey))) {
		event.preventDefault();
		contextForEntry(origin);
	} else if (key === "Enter" || key === " ") {
		event.preventDefault();
		if (event.repeat) { return; }
		if (key === "Enter") { openEntry(origin); }
		else { selectItem(origin, false, true); }
	} else if (drive && key === "Delete") {
		event.preventDefault();
		if (selectedEntries.size > 1) { openDirectoryBatch("delete", target); }
		else { openItemDialog("delete", { ...(selectedEntries.values().next().value || origin), trigger: target }); }
	} else if (drive && key === "F2" && selectedEntries.size <= 1) {
		event.preventDefault();
		openItemDialog("rename", { ...(selectedEntries.values().next().value || origin), trigger: target });
	}
}

function bindSelectionPointer(zone) {
	// Some browsers dispatch touch clicks as MouseEvents. Remember the actual
	// pointer for this gesture, never infer input type from viewport width.
	let pointerType, dragging = false;
	zone.addEventListener("pointerdown", event => {
		pointerType = event.pointerType;
		dragging = false;
	});
	// A cancelled native drag can still synthesize a click on the common
	// ancestor of the source and destination. It isn't a background click.
	zone.addEventListener("dragstart", () => { dragging = true; });
	zone.addEventListener("click", event => {
		if ((dragging && event.detail) || event.defaultPrevented || (!cardWorkspaceOpen() && explorer.view !== "search")) { return; }
		const target = event.target;
		const menu = target.closest("[data-action='menu']");
		if (menu) {
			const entry = cardEntries.get(menu.closest(".file-card"));
			if (entry) { openItemMenu(menu, entry); }
			return;
		}
		const entry = targetEntry(target);
		if (!entry) {
			if (!target.closest("button, a, input, textarea, select, details, form, [contenteditable], .selection-bar, .file-card, .catalog-row, .breadcrumbs, .workspace-controls")) {
				clearDirectorySelection();
			}
			return;
		}
		const touch = (event.pointerType || pointerType) === "touch";
		if (!event.detail || (touch && !selectionMode)) { openEntry(entry); return; }
		selectItem(entry, event.shiftKey, event.ctrlKey || event.metaKey || (selectionMode && !event.shiftKey));
	});
	zone.addEventListener("dblclick", event => {
		if (dragging || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey || pointerType === "touch" || event.defaultPrevented) { return; }
		const entry = targetEntry(event.target);
		if (entry) { openEntry(entry); }
	});
	zone.addEventListener("contextmenu", event => {
		const entry = targetEntry(event.target);
		if (!entry || !cardWorkspaceOpen() || event.defaultPrevented) { return; }
		event.preventDefault();
		contextForEntry(entry, event.button === 2 ? { x: event.clientX, y: event.clientY } : undefined);
	});
}

function bindDirectoryItems() {
	const directory = document.getElementById("file-browser");
	thumbnailObserver = makeThumbnailObserver();
	let list = false;
	try { list = localStorage.getItem(directoryLayoutKey) === "list"; } catch { /* unavailable */ }
	setDirectoryLayout(list);
	document.getElementById("search-grid").addEventListener("click", () => setDirectoryLayout(false, true));
	document.getElementById("search-list").addEventListener("click", () => setDirectoryLayout(true, true));
	document.getElementById("view-grid").addEventListener("click", () => setDirectoryLayout(false, true));
	document.getElementById("view-toggle").addEventListener("click", () => setDirectoryLayout(true, true));
	document.getElementById("global-search").setAttribute("aria-keyshortcuts", "/");
	document.getElementById("selection-toggle").addEventListener("click", () => {
		if (selectionMode) { clearDirectorySelection(); }
		else { explorer.revision++; selectionMode = true; updateDirectorySelection(); }
	});
	document.getElementById("select-loaded").addEventListener("click", selectLoadedCards);
	document.getElementById("clear-selection").addEventListener("click", clearDirectorySelection);
	window.addEventListener("pagehide", () => { if (activeBatch) { activeBatch.stop = true; } });
	document.getElementById("search-download").addEventListener("click", () => downloadEntries([...selectedEntries.values()]));
	document.getElementById("search-copy").addEventListener("click", event => openDirectoryBatch("copy", event.currentTarget));
	document.getElementById("selection-bar").addEventListener("click", runDirectorySelectionAction);
	bindSelectionOverflow();
	directory.addEventListener("listing-change", listingChanged);
	const zone = document.getElementById("drop-zone");
	bindMarquee(zone, directory);
	bindSelectionPointer(zone);
	document.addEventListener("keydown", handleDirectoryShortcut);
}
