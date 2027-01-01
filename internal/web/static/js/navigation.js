"use strict";

let routeRead;
let closeSearchDialog;
let renderedEntry;
let baseView = "files";
let directFileParent;
const searches = new Map();

function currentViewHeading() {
	return document.getElementById(catalog && catalog.view !== "starred" ? "catalog-heading" : baseView === "home" ? "home-heading" : "directory-heading");
}

function followWorkspaceLink(event) {
	if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) { return; }
	event.preventDefault();
	closeSidebar();
	void navigateTo(event.currentTarget.pathname, { trigger: event.currentTarget });
}

function newRouteEntry(path, from) {
	const key = crypto.getRandomValues(new Uint32Array(2)).join(".");
	return { key, path, from };
}

function navigateTo(path, { trigger, replace = false, gallery } = {}) {
	const route = parseFileRoute(path);
	if (!route) { return; }
	const entry = history.state;
	if (entry?.path === route.path && location.pathname === route.path) {
		if (renderedEntry === entry.key) {
			clearDirectorySelection();
			showRouteSearch("");
			currentViewHeading().focus();
		}
		else if (route.view !== "file") { return renderRoute(); }
		else if (!document.getElementById("preview-modal").open) { return renderRoute(trigger); }
		return;
	}
	const switching = route.view === "file" && parseFileRoute(entry?.path)?.view === "file";
	const from = switching ? entry.from :
		route.view === "file" && !replace && renderedEntry === entry?.key ? entry.key : null;
	const next = newRouteEntry(route.path, from);
	if (replace || switching) { history.replaceState(next, "", route.path); }
	else { history.pushState(next, "", route.path); }
	return renderRoute(trigger, true, gallery);
}

function showRouteSearch(term, debounce = false, options) {
	const key = history.state?.key;
	if (!key || key !== renderedEntry) { return; }
	searches.delete(key);
	if (term || options?.filtered) {
		searches.set(key, { term, options });
		if (searches.size > 32) { searches.delete(searches.keys().next().value); }
	}
	const view = searches.has(key) ? "search" : baseView;
	const changed = view !== (catalog?.view ?? baseView);
	showCatalog(view, term, debounce, options ?? null);
	if (changed) {
		animateRouteHeading(currentViewHeading());
	}
}

function showFolderForAction() {
	if (baseView === "files") { showRouteSearch(""); }
	else { void navigateTo("/files"); }
}

function dismissPreview() {
	if (preview.active?.file?.historical) { closePreview(); return; }
	if (!document.getElementById("preview-modal").open) { return; }
	closePreview();
	const entry = history.state;
	if (entry?.from) { history.back(); }
	else { void navigateTo(directFileParent ? `/folders/${directFileParent}` : "/files", { replace: true }); }
}

function setRoutePanel(message, { failed = false, retry = false } = {}) {
	const panel = document.getElementById("route-panel");
	panel.hidden = !message;
	panel.classList.toggle("is-error", failed);
	document.getElementById("route-icon").hidden = !failed;
	document.getElementById("route-skeleton").hidden = failed || !message;
	const text = document.getElementById("route-message");
	text.textContent = message;
	document.getElementById("route-home").hidden = !failed;
	document.getElementById("route-retry").hidden = !retry;
	if (failed) { text.focus(); }
}

function resetRouteView() {
	renderedEntry = null;
	directFileParent = null;
	thumbnailObserver?.clear();
	stopHomeFiles();
	showCatalog(null);
	for (const kind of ["file", "folder"]) {
		listings[kind]?.controller.abort();
		delete listings[kind];
		document.getElementById(`${kind}-list`).replaceChildren();
	}
	currentFolderId = null;
	folderPath = [];
	document.getElementById("new-folder-form").hidden = true;
	setRouteControls(false);
}

function setRouteControls(enabled) {
	for (const id of ["global-search", "filter-toggle", "new-folder", "upload"]) {
		document.getElementById(id).disabled = !enabled;
	}
}

async function routeMetadata(path, read) {
	const res = await api(path, { signal: read.controller.signal });
	if (!res.ok) {
		const err = new Error("Could not read item metadata");
		err.status = res.status;
		throw err;
	}
	return res.data;
}

function routeIsCurrent(read, view) {
	if (read !== routeRead || read.controller.signal.aborted) { return false; }
	return view ? canUsePreview(view) : getToken() && session.read()?.epoch === read.epoch;
}

function workspaceGallery(id) {
	if (explorer.view === "home") { return ImageViewer.snapshot(homeImagesSource, id, true); }
	const page = explorer.view === "files" ? listings.file : catalog;
	if (!page || page.epoch !== session.read()?.epoch || page.controller.signal.aborted) { return null; }
	return ImageViewer.snapshot(explorer.loadedOrder, id, !page.loaded || page.loading || !!page.cursor);
}

function changeGalleryImage(view, direction) {
	if (!currentPreview(view) || !view.gallery) { return; }
	const gallery = ImageViewer.adjacent(view.gallery, direction);
	if (gallery) { return navigateTo("/files/" + gallery.candidates[gallery.index].id, { gallery }); }
}

async function renderRoute(trigger, focus = true, gallery) {
	cancelMarquee();
	routeRead?.controller.abort();
	cancelRouteMotion();
	cancelDirectoryDrag();
	if (!getToken()) { redirectToLogin(); return; }
	const route = parseFileRoute(location.pathname);
	const entry = history.state;
	closeItemMenu();
	closeFileDetails();
	closeItemDialog();
	closeTrashDialog();
	closeSearchDialog?.();
	closeShareModal();
	const view = route?.view === "file" ? beginPreview(route.id, trigger) : null;
	if (!view) { closePreview(); }
	const read = { controller: view?.controller ?? new AbortController(), epoch: session.read()?.epoch };
	routeRead = read;

	// The catalog under a preview remains current. Back can restore focus and
	// pagination without fetching the same catalog again.
	if (entry?.key && entry.key === renderedEntry) { return; }
	const overlay = gallery || (route?.view === "file" && entry?.from && entry.from === renderedEntry);
	if (view && overlay) {
		view.gallery = gallery || workspaceGallery(view.id);
		if (view.gallery) { showGallery(view); }
	}
	if (!overlay) {
		resetRouteView();
		setRoutePanel("Loading…");
	}
	try {
		const file = route.view === "file" ? await routeMetadata(`/api/v1/files/${route.id}`, read) : null;
		if (!routeIsCurrent(read, view)) { return; }
		if (view && file?.id !== view.id) { throw new Error("Invalid file metadata"); }
		if (!overlay) {
			const folder = file ? file.folder_id : route.view === "folder" ? route.id : null;
			const crumbs = folder ? await routeMetadata(`/api/v1/folders/${folder}/path`, read) : [];
			if (!routeIsCurrent(read, view)) { return; }

			baseView = file || route.view === "folder" ? "files" : route.view;
			directFileParent = file ? folder : null;
			renderedEntry = file ? null : entry?.key;
			const search = searches.get(renderedEntry);
			const query = search?.term ?? "";
			setRoutePanel("");
			setRouteControls(true);
			currentFolderId = folder;
			showCatalog(search ? "search" : baseView, query, false, search?.options);
			document.getElementById("global-search").value = query;

			if (baseView === "files") {
				folderPath = crumbs;
				const loading = loadFolder(folder);
				if (view) {
					void loading.then(() => {
						if (!currentPreview(view) || !view.file || !PreviewImage.supports(view.file.mime?.toLowerCase())) { return; }
						view.gallery = workspaceGallery(view.id);
						if (view.gallery) { showGallery(view); }
					});
				}
			} else if (baseView === "home") {
				void loadHomeFiles();
			}
			if (focus && !file) {
				const heading = currentViewHeading();
				heading.focus();
				animateRouteHeading(heading);
			}
		}
		if (file) {
			const path = CSS.escape(route.path);
			const control = trigger || document.querySelector(
				`[data-object-path="${path}"], #file-list [data-id="${route.id}"] .card-open`
			);
			await openPreview(file, control, view);
		}
	} catch (error) {
		if (!routeIsCurrent(read, view)) { return; }
		if (view?.gallery) {
			failPreview(view, error.status === 404 ? new PreviewDisplayError("This image is unavailable.") : error);
			return;
		}
		if (view) { closePreview(); }
		resetRouteView();
		const item = route?.view === "file" ? "file" : "folder";
		const missing = error.status === 404;
		setRoutePanel(missing ? `This ${item} is unavailable.` : `Could not open this ${item}.`, { failed: true, retry: !missing });
	}
}

function initNavigation(initialPath) {
	const path = parseFileRoute(initialPath)?.path ?? "/files";
	const entry = history.state?.path === path && history.state?.key ? history.state : newRouteEntry(path, null);
	history.replaceState(entry, "", path);
	window.addEventListener("popstate", () => {
		closeSidebar();
		void renderRoute();
	});
	window.addEventListener("pageshow", (event) => {
		if (!event.persisted) { return; }
		resetSelectionWorkspace(null);
		const current = session.read();
		if (!current?.access) { redirectToLogin(); return; }
		if (current.epoch !== observedEpoch) {
			document.getElementById("app").hidden = true;
			routeRead?.controller.abort();
			closePreview();
			cancelTransfers();
			// A restored document can receive queued events from the preceding
			// sign-in. Boot with the current credentials at this same URL.
			observedEpoch = current.epoch;
			location.reload();
			return;
		}
		renderedEntry = null;
		void renderRoute(null, false);
	});
	document.getElementById("route-home").addEventListener("click", () => navigateTo("/files", { replace: true }));
	document.getElementById("route-retry").addEventListener("click", () => renderRoute());
	document.getElementById("files-home").addEventListener("click", followWorkspaceLink);
	return renderRoute(null, false);
}
