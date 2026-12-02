"use strict";

const catalogTitles = { search: "Search results", trash: "Trash", shares: "Public links" };
const catalogEmpty = { search: "No matching files or folders.", trash: "Trash is empty.", shares: "No active public links." };
let catalog = null;
let searchTimer;

function showCatalog(view, query = "", debounce = false) {
	clearTimeout(searchTimer);
	catalog?.controller.abort();
	catalog = view === "files" ? null : {
		view, query, controller: new AbortController(), epoch: session.read()?.epoch,
		seen: new Set(), cursor: null, loading: false, loaded: false, ready: !debounce,
	};
	const panel = document.getElementById("catalog-panel");
	panel.hidden = !catalog;
	document.getElementById("file-browser").hidden = Boolean(catalog);
	document.getElementById("trash-quota").hidden = view !== "trash";
	for (const control of document.querySelectorAll("[data-catalog-view]")) {
		if (control.dataset.catalogView === view) { control.setAttribute("aria-current", "page"); }
		else { control.removeAttribute("aria-current"); }
	}
	if (view !== "search") { document.getElementById("global-search").value = ""; }
	const list = document.getElementById("catalog-results");
	list.replaceChildren();
	if (!catalog) { return; }
	document.getElementById("catalog-heading").textContent = catalogTitles[view];
	document.getElementById("catalog-more").hidden = true;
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
	return catalog === request && session.read()?.epoch === request.epoch;
}

function setCatalogFeedback(message, error = false, busy = false) {
	const feedback = document.getElementById("catalog-feedback");
	feedback.textContent = message;
	feedback.hidden = !message;
	feedback.classList.toggle("error", error);
	document.getElementById("catalog-results").setAttribute("aria-busy", String(busy));
}

async function loadCatalogResults(request) {
	if (!request || !request.ready || request.loading || (request.loaded && !request.cursor)) { return; }
	const more = document.getElementById("catalog-more");
	const list = document.getElementById("catalog-results");
	const moveFocus = document.activeElement === more;
	const params = new URLSearchParams();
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
		for (const item of response.data.items) {
			const key = `${item.kind || "share"}:${item.id}`;
			if (request.seen.has(key)) { continue; }
			request.seen.add(key);
			const row = catalogRow(request, item);
			list.appendChild(row);
			firstNew ||= row;
		}
		request.loaded = true;
		request.cursor = response.data.next_cursor || null;
		more.textContent = "Show more";
		more.hidden = !request.cursor;
		setCatalogFeedback(list.childElementCount ? "" : catalogEmpty[request.view]);
		if (moveFocus && (document.activeElement === more || document.activeElement === document.body)) {
			(firstNew?.querySelector("button") || document.getElementById("catalog-heading")).focus();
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
	const row = document.createElement("li");
	row.className = "catalog-row";
	const detail = document.createElement("div");
	detail.className = "catalog-row-detail";
	const name = document.createElement("p");
	name.className = "catalog-row-name";
	name.textContent = item.name || item.file_name;
	const meta = document.createElement("p");
	meta.className = "catalog-row-meta";
	const label = item.kind === "folder" ? "Folder" : "File";
	row.appendChild(detail);
	detail.append(name, meta);

	if (request.view === "search") {
		const open = catalogButton(item.name, "catalog-row-name", (button) => openSearchResult(request, item, button));
		name.replaceWith(open);
		meta.textContent = `${label} · ${item.path}`;
	} else if (request.view === "trash") {
		meta.textContent = `${label} · ${item.original_path} · Deleted ${new Date(item.deleted_at).toLocaleString()} · Retained until ${new Date(item.expires_at).toLocaleString()}`;
		if (item.restorable) {
			const restore = catalogButton("Restore", "btn btn-secondary", (trigger) =>
				openItemDialog("restore", { item, kind: item.kind, trigger }));
			restore.setAttribute("aria-label", `Restore ${item.name}`);
			row.appendChild(restore);
		} else {
			meta.textContent += " · Awaiting permanent cleanup";
		}
	} else {
		meta.textContent = `Created ${new Date(item.created_at).toLocaleString()} · Expires ${new Date(item.expires_at).toLocaleString()}`;
		const revoke = catalogButton("Revoke", "btn btn-secondary", (trigger) =>
			openItemDialog("revoke", { item: { ...item, name: item.file_name }, kind: "link", trigger }));
		revoke.setAttribute("aria-label", `Revoke link for ${item.file_name}`);
		row.appendChild(revoke);
	}
	return row;
}

async function openSearchResult(request, item, trigger) {
	if (item.kind === "folder") {
		folderPath = [...item.ancestors];
		showCatalog("files");
		openFolder(item);
		return;
	}
	const attempt = Symbol();
	request.opening = attempt;
	try {
		const result = await api(`/api/v1/files/${encodeURIComponent(item.id)}`, { signal: request.controller.signal });
		if (!currentCatalog(request) || request.opening !== attempt) { return; }
		if (!result.ok) { throw new Error(errorMessage(result.data)); }
		await openPreview(result.data, trigger);
	} catch (error) {
		if (currentCatalog(request) && request.opening === attempt) {
			showStatus(`Could not open file. ${errorMessage(error)}`, true);
		}
	}
}

function bindBeta5Catalog() {
	const input = document.getElementById("global-search");
	const search = (debounce) => {
		const term = input.value.trim();
		showCatalog(term ? "search" : "files", term, debounce);
	};
	input.addEventListener("input", () => search(true));
	input.addEventListener("keydown", (event) => {
		if (event.key === "Escape" && catalog?.view === "search") {
			event.preventDefault();
			showCatalog("files");
		}
	});
	document.getElementById("search-form").addEventListener("submit", (event) => {
		event.preventDefault();
		search(false);
	});
	document.getElementById("catalog-more").addEventListener("click", () => loadCatalogResults(catalog));
	for (const button of document.querySelectorAll("[data-catalog-view]")) {
		button.addEventListener("click", () => {
			closeSidebar();
			const view = button.dataset.catalogView;
			showCatalog(view);
			if (view === "files") { void loadFolder(currentFolderId); }
			document.getElementById(view === "files" ? "directory-heading" : "catalog-heading").focus();
		});
	}
}
