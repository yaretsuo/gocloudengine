"use strict";

const directoryLayoutKey = "gce.directory.layout";
let selectionAnchor;

function loadedCards() {
	return [...document.querySelectorAll(".file-grid > .file-card")];
}

function selectCard(card, selected) {
	const entry = cardEntries.get(card);
	if (selected) { selectedEntries.set(entry.key, entry); }
	else { selectedEntries.delete(entry.key); }
	card.classList.toggle("is-selected", selected);
	card.querySelector(".card-open").setAttribute("aria-pressed", String(selected));
}

function updateDirectorySelection() {
	const toggle = document.getElementById("selection-toggle");
	const hasItems = Boolean(document.querySelector(".file-grid > .file-card"));
	toggle.hidden = !hasItems && !selectionMode;
	toggle.setAttribute("aria-pressed", String(selectionMode));
	document.getElementById("selection-bar").hidden = !selectionMode;
	const count = selectedEntries.size;
	const countLabel = document.getElementById("selection-count");
	const text = `${count} selected`;
	if (countLabel.textContent !== text) { countLabel.textContent = text; }
	document.getElementById("selection-move").disabled = !count;
	document.getElementById("selection-delete").disabled = !count;
	document.getElementById("select-loaded").disabled = !hasItems;
}

function clearDirectorySelection() {
	if (selectionMode) {
		const restoreFocus = document.getElementById("selection-bar").contains(document.activeElement);
		for (const card of loadedCards()) {
			card.classList.remove("is-selected");
			card.querySelector(".card-open").removeAttribute("aria-pressed");
		}
		selectionMode = false;
		selectionAnchor = null;
		selectedEntries.clear();
		updateDirectorySelection();
		if (restoreFocus) { document.getElementById("selection-toggle").focus(); }
	}
}

function enterSelectionMode() {
	if (selectionMode) { return; }
	selectionMode = true;
	for (const card of loadedCards()) { selectCard(card, false); }
	updateDirectorySelection();
}

function selectLoadedCards() {
	enterSelectionMode();
	for (const card of loadedCards()) { selectCard(card, true); }
	updateDirectorySelection();
}

function selectFromCard(card, extend) {
	enterSelectionMode();
	if (extend && selectionAnchor?.isConnected) {
		const cards = loadedCards();
		const a = cards.indexOf(selectionAnchor), b = cards.indexOf(card);
		for (const entry of cards.slice(Math.min(a, b), Math.max(a, b) + 1)) { selectCard(entry, true); }
	} else {
		selectCard(card, !selectedEntries.has(cardEntries.get(card).key));
		selectionAnchor = card;
	}
	updateDirectorySelection();
}

function setDirectoryLayout(list, persist = false) {
	document.getElementById("file-browser").classList.toggle("view-list", list);
	document.getElementById("view-toggle").setAttribute("aria-pressed", String(list));
	thumbnailObserver?.setLayout(!list);
	if (persist) {
		try { localStorage.setItem(directoryLayoutKey, list ? "list" : "grid"); } catch { /* unavailable */ }
	}
}

function openDirectoryBatch(mode, trigger) {
	if (!selectedEntries.size) { return; }
	const batch = [...selectedEntries.values()];
	openItemDialog(mode, { kind: "items", item: { name: folderPath.at(-1)?.name || "My files" }, trigger, batch });
}

async function submitDirectoryBatch(action) {
	const target = action.destination?.id ?? null;
	const moving = action.mode === "move";
	if (moving && (!action.destination || target === action.source)) { return; }
	const epoch = session.read()?.epoch;
	action.saving = true;
	updateItemDialog(action);
	const cancel = document.getElementById("item-cancel");
	cancel.textContent = "Stop after current item";
	cancel.focus();

	const updated = new Set();
	const errors = [];
	let completed = 0, rejected = 0, unknown = 0;
	for (const entry of action.batch) {
		if (itemAction !== action || session.read()?.epoch !== epoch) { break; }
		const { item, kind, key } = entry;
		try {
			const res = moving ? await moveItem(kind, item.id, target)
				: await api(`/api/v1/${kind}s/${encodeURIComponent(item.id)}`, { method: "DELETE" });
			if (res.ok) {
				completed++;
				updated.add(kind);
				if (selectedEntries.get(key) === entry) { selectedEntries.delete(key); }
			} else if (res.status >= 400 && res.status < 500 && res.status !== 408) {
				rejected++;
				if (errors.length < 5) { errors.push(`${item.name}: ${errorMessage(res.data)}`); }
			} else {
				throw new Error("Result unknown. Check the affected folders or Trash before trying again.");
			}
		} catch (error) {
			unknown++;
			updated.add(kind);
			if (selectedEntries.get(key) === entry) { selectedEntries.delete(key); }
			if (errors.length < 5) { errors.push(`${item.name}: ${errorMessage(error)}`); }
			break;
		}
	}
	if (session.read()?.epoch !== epoch) { return; }
	const skipped = action.batch.length - completed - rejected - unknown;
	const outcome = `${completed} of ${action.batch.length} ${moving ? "moved" : "sent to Trash"}`;
	const summary = [outcome, rejected && `${rejected} failed`, unknown && `${unknown} unknown`,
		skipped && `${skipped} not started`].filter(Boolean).join(" · ");
	for (const kind of updated) { refreshAfterMove(kind, action.source, moving ? target : action.source); }
	if (!moving && updated.size) { void loadProfile(); }

	if (itemAction === action && errors.length) {
		action.saving = false;
		action.complete = true;
		updateItemDialog(action);
		cancel.textContent = "Done";
		setItemError([summary, ...errors].join("\n"));
	} else {
		if (itemAction === action) { closeItemDialog(); }
		showStatus(summary, Boolean(rejected || unknown || skipped));
	}
	if (selectionMode && !selectedEntries.size) { clearDirectorySelection(); }
	else { updateDirectorySelection(); }
}

function handleDirectoryShortcut(event) {
	const target = event.target;
	if (event.defaultPrevented || !(target instanceof Element) || target.closest("input, textarea, select, [contenteditable], [inert]")
		|| document.querySelector("dialog[open], .sidebar.is-open") || menuSelection) { return; }
	const key = event.key;
	if (key === "/" && !event.ctrlKey && !event.metaKey && !event.altKey) {
		const input = document.getElementById("global-search");
		if (!input.disabled) { event.preventDefault(); input.focus(); }
		return;
	}
	if (!directoryIsOpen() || !target.closest("#file-browser")) { return; }
	const card = target.closest(".file-card");
	const entry = cardEntries.get(card);
	if (entry && (key === "ContextMenu" || (key === "F10" && event.shiftKey))) {
		event.preventDefault();
		openItemMenu(card.querySelector('[data-action="menu"]'), entry, { trigger: target });
	} else if (key.toLowerCase() === "a" && (event.ctrlKey || event.metaKey) && !event.altKey) {
		event.preventDefault();
		selectLoadedCards();
	} else if (key === "Escape" && selectionMode) {
		event.preventDefault();
		clearDirectorySelection();
	} else if (key === "Delete" && (selectedEntries.size || entry)) {
		event.preventDefault();
		if (selectedEntries.size) { openDirectoryBatch("delete", target); }
		else { openItemDialog("delete", { ...entry, trigger: target }); }
	} else if (key === "F2") {
		const selected = selectedEntries.size ? [...selectedEntries.values()] : [entry];
		if (selected.length !== 1 || !selected[0]) { return; }
		event.preventDefault();
		openItemDialog("rename", { ...selected[0], trigger: target });
	}
}

function bindDirectoryItems() {
	const directory = document.getElementById("file-browser");
	const layout = document.getElementById("view-toggle");
	thumbnailObserver = makeThumbnailObserver();
	let list = false;
	try { list = localStorage.getItem(directoryLayoutKey) === "list"; } catch { /* unavailable */ }
	setDirectoryLayout(list);
	layout.addEventListener("click", () => setDirectoryLayout(layout.getAttribute("aria-pressed") !== "true", true));
	document.getElementById("global-search").setAttribute("aria-keyshortcuts", "/");
	document.getElementById("selection-toggle").addEventListener("click", () => {
		if (selectionMode) { clearDirectorySelection(); }
		else { enterSelectionMode(); }
	});
	document.getElementById("select-loaded").addEventListener("click", selectLoadedCards);
	for (const mode of ["move", "delete"]) {
		document.getElementById(`selection-${mode}`).addEventListener("click", event => openDirectoryBatch(mode, event.currentTarget));
	}
	directory.addEventListener("listing-change", updateDirectorySelection);
	directory.addEventListener("click", event => {
		const card = event.target.closest(".file-card");
		const entry = cardEntries.get(card);
		if (!entry) { return; }
		const menu = event.target.closest("[data-action='menu']");
		if (menu) { openItemMenu(menu, entry); return; }
		const trigger = event.target.closest(".card-open");
		if (!trigger) { return; }
		if (selectionMode || event.ctrlKey || event.metaKey || event.shiftKey) { selectFromCard(card, event.shiftKey); }
		else if (entry.kind === "folder") { openFolder(entry.item); }
		else { void navigateTo(`/files/${entry.item.id}`, { trigger }); }
	});
	directory.addEventListener("contextmenu", event => {
		const card = event.target.closest(".file-card");
		const entry = cardEntries.get(card);
		if (!entry || !directoryIsOpen() || event.defaultPrevented) { return; }
		event.preventDefault();
		const trigger = event.target.closest('.card-open, [data-action="menu"], summary') || card.querySelector(".card-open");
		const point = event.button === 2 ? { x: event.clientX, y: event.clientY } : undefined;
		openItemMenu(card.querySelector('[data-action="menu"]'), entry, { trigger, point });
	});
	document.addEventListener("keydown", handleDirectoryShortcut);
}
