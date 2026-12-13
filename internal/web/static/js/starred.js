"use strict";

const starLimit = 100;
let changingStars = false;
const starChanges = typeof BroadcastChannel === "function" ? new BroadcastChannel("gce.starred") : null;

function cardWorkspaceOpen() {
	return (explorer.view === "files" || explorer.view === "starred") &&
		!document.getElementById("file-browser").hidden && !document.getElementById("upload").disabled;
}

function prepareStarred(view) {
	const starred = view === "starred";
	const browser = document.getElementById("file-browser");
	browser.classList.toggle("starred-view", starred);
	browser.removeAttribute("aria-busy");
	document.getElementById("starred-more").hidden = true;
	document.getElementById("starred-feedback").hidden = true;
	if (!starred) { return; }
	thumbnailObserver?.clear();
	catalog.groups = { folder: [], file: [] };
	document.getElementById("directory-empty").hidden = true;
	const heading = document.getElementById("directory-heading");
	heading.textContent = heading.title = "Starred";
	for (const kind of ["folder", "file"]) {
		document.getElementById(`${kind}-section`).hidden = true;
		for (const id of ["retry", "more", "feedback"]) { document.getElementById(`${kind}-${id}`).hidden = true; }
		const list = document.getElementById(`${kind}-list`);
		list.replaceChildren();
		list.classList.remove("dense-grid");
	}
}

// A single cursor covers both sections. Keep the visual order for Explorer.
function appendStarred(request, items) {
	cancelMarquee();
	let first;
	for (const kind of ["folder", "file"]) {
		const batch = items.filter(item => item.kind === kind);
		if (!batch.length) { continue; }
		const list = document.getElementById(`${kind}-list`);
		const group = request.groups[kind];
		if (kind === "file") {
			for (const item of batch) { item.folder_id = item.parent_id; }
		}
		const offset = group.length;
		document.getElementById(`${kind}-section`).hidden = false;
		renderCards(kind, batch, list, group);
		list.classList.toggle("dense-grid", group.length >= 100);
		setCount(`${kind}-count`, group.length);
		first ??= group[offset].card;
	}
	rebuildOrder();
	return first;
}

function showStarIndicator(entry) {
	const { control, item } = entry;
	const old = control.querySelector(".star-indicator");
	if (!item.starred) {
		old?.remove();
		control.removeAttribute("aria-description");
	} else if (!old) {
		const mark = document.createElement("span");
		mark.className = "star-indicator";
		mark.title = "Starred";
		mark.innerHTML = iconMarkup("star");
		control.prepend(mark);
		control.setAttribute("aria-description", "Starred");
	}
}

function selectedStarTargets() {
	return selectedEntries.size <= starLimit ? [...selectedEntries.values()] : [];
}

function updateStarActions(scope, entries) {
	const attribute = scope.id === "file-menu" ? "data-menu-action" : "data-selection-action";
	for (const action of ["star", "unstar"]) {
		const button = scope.querySelector(`[${attribute}="${action}"]`);
		button.hidden = !entries.some(({ item }) => Boolean(item.starred) === (action === "unstar"));
		button.disabled = changingStars;
	}
}

function refreshStars() {
	if (baseView === "files") {
		for (const kind of ["folder", "file"]) { void reloadListing(kind, currentFolderId, true); }
	}
	if (catalog?.view === "starred" || catalog?.view === "search") {
		showCatalog(catalog.view, catalog.query);
	}
}

// Request a fresh owner-scoped read in other tabs. No IDs or credentials cross tabs.
starChanges?.addEventListener("message", () => {
	if (getToken() && explorer.view) { refreshStars(); }
});

async function changeStars(action, entries) {
	if (batchBusy() || marquee?.geometry || !entries.length || entries.length > starLimit) { return; }
	const epoch = session.read()?.epoch;
	const starred = action === "star";
	const items = entries.map(({ kind, item }) => ({ kind, id: item.id }));
	changingStars = true;
	updateDirectorySelection();
	try {
		const res = await api("/api/v1/starred", { method: "PATCH", body: JSON.stringify({ starred, items }) });
		if (session.read()?.epoch !== epoch) { return; }
		if (!res.ok) {
			closeItemMenu();
			if (res.status >= 500 || res.status === 408) { throw new Error(); }
			showStatus(errorMessage(res.data), true);
			if (res.status === 404) { refreshStars(); }
			return;
		}
		starChanges?.postMessage("refresh");
		closeItemMenu();
		if (entries.some(entry => loadedEntry(entry.key) !== entry) || explorer.view === "starred") {
			refreshStars();
			return;
		}
		cancelMarquee();
		for (const entry of entries) {
			entry.item.starred = starred;
			showStarIndicator(entry);
		}
	} catch {
		if (session.read()?.epoch !== epoch) { return; }
		closeItemMenu();
		refreshStars();
		starChanges?.postMessage("refresh");
		showStatus("Starred update unconfirmed. Check current marks before trying again.", true);
	} finally {
		changingStars = false;
		updateDirectorySelection();
	}
}
