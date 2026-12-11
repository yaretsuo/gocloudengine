"use strict";

const folderPath = id => id ? "/folders/" + id : "/files";
const objectPath = object => object.kind === "folder" ? folderPath(object.id) : "/files/" + object.id;
const filesPage = byId("files-page");
const catalogItems = [];
const publicShares = [];
const demoFolder = (id, name, parent = "") => {
  const item = { id, name, parent, kind: "folder", owner: demoProfile.id, size: 0n, created: dated(-86400000 * 12) };
  catalogItems.push(item);
  return item;
};
const demoFile = (id, name, parent, size, format = "text") => {
  const item = { id, name, parent, size, format, kind: "file", owner: demoProfile.id, created: dated(-86400000 * 4) };
  catalogItems.push(item);
  return item;
};

for (const [id, name] of [
  ["projects","Projects"],["reports","Reports"],["brand","Brand assets"],["notes","Notes"],
  ["media","Media"],["archive","Archive"],["shared","Shared with team"],["review","Review queue"],
]) demoFolder(id, name);
demoFolder("launch", "Launch assets", "projects");
demoFolder("handoff", "Handoff", "launch");
demoFolder("research", "Research", "projects");
demoFolder("operations", "Operations", "reports");
demoFolder("weekly", "Weekly updates", "reports");
demoFolder("empty", "New workspace", "projects");
const referenceFile = demoFile("dashboard-reference", "Dashboard reference.jpg", "", 169855n, "image");
demoFile("release-review", "Release review.pdf", "", 1432n, "pdf");
const handoffFile = demoFile("handoff-notes", "Handoff notes.txt", "", 846n);
for (const name of ["Capacity snapshot.csv", "Release checklist.md", "Runbook.txt", "Roadmap.md", "Access notes.txt", "Backup plan.txt", "Invoice log.csv"]) {
  demoFile("file-" + catalogItems.length, name, "", 960n + BigInt(name.length * 38));
}
demoFile("project-notes", "Handoff notes.txt", "projects", 516n);
demoFile("launch-notes", "Launch checklist.txt", "launch", 625n);
demoFile("weekly-report", "Weekly report.pdf", "weekly", 1432n, "pdf");
demoFile("archive-notes", "Previous notes.txt", "archive", 314n);
for (const [name, parent] of [["Retired plan.txt","projects"],["Discarded notes.txt",""],["Recovered appendix.txt","reports"]]) {
  const item = demoFile("trash-" + catalogItems.length, name, parent, 712n);
  item.deleted = dated(-86400000 * 2);
  item.oldPath = "/" + name;
  item.deletedBy = item.id;
}
publicShares.push(
  { id: "handoff-demo", item: handoffFile.id, created: dated(-86400000), expires: dated(6 * 86400000) },
  { id: "design-demo", item: referenceFile.id, created: dated(-86400000 * 3), expires: dated(27 * 86400000) },
  { id: "expired-demo", item: handoffFile.id, created: dated(-86400000 * 8), expires: dated(-86400000) },
);

const selectedFiles = new Set();
const selectedTrash = new Set();
const directoryFaults = new Set(["archive:file", "review:folder"]);
let routeFault = true;
let fileMenu;
let fileMenuTrigger;
let workspacePath = "/files";
let previewOrigin;
let previewReturnFocus;
let folderId = "";
let fileView = "files";
let searchText = "";
let searchOrigin = "/files";
let searchTimer;
let dragItemId;
let selectionMode = false;
let selectionAnchor;
let loaded = { folder: 6, file: 8, listing: 5 };
let catalogFault = false;
const failedCatalogRoutes = new Set();
let catalogViewport;
let fileFormOpen = false;
let useList = false;
try { useList = localStorage.getItem("gce.prototype.layout") === "list"; } catch { /* Optional preference. */ }

const currentOwner = () => demoSession?.account.id;
const isOwned = item => item.owner === currentOwner();
const findFile = id => catalogItems.find(item => item.id === id);
const ownedFile = id => catalogItems.find(item => item.id === id && isOwned(item));
const getDirectory = id => id ? ownedFile(id) : null;
const activeItems = () => catalogItems.filter(item => isOwned(item) && !item.deleted);
const accountStorageUsed = account => account.used + catalogItems.filter(item => item.owner === account.id)
  .reduce((total, item) => total + item.size, 0n);
const fileUsage = () => catalogItems.filter(item => item.owner === demoProfile.id).reduce((total, item) => total + item.size, 0n);
const trashUsage = () => catalogItems.filter(item => item.owner === demoProfile.id && item.deleted).reduce((total, item) => total + item.size, 0n);
const shareActive = share => !share.revoked && Date.parse(share.expires) > Date.now() && findFile(share.item) && !findFile(share.item).deleted;

function breadcrumbsFor(id) {
  const result = [];
  for (let folder = findFile(id); folder; folder = findFile(folder.parent)) result.unshift(folder);
  return result;
}

function displayPath(id) {
  return ["My files", ...breadcrumbsFor(id).map(item => item.name)].join(" / ");
}

function fiscalPath(item) {
  return "/" + [...breadcrumbsFor(item.parent).map(parent => parent.name), item.name].join("/");
}

function prepareWorkspaceRoute(path, target) {
  clearTimeout(searchTimer);
  closeFileMenu(false);
  const returningFromPreview = Boolean(previewOrigin && target === previewOrigin);
  previewReturnFocus = returningFromPreview ? workspacePath.slice(7) : undefined;
  previewOrigin = undefined;
  if (workDialog.open) hideWorkDialog(false);
  if (path !== workspacePath && !path.startsWith("/files/") && !returningFromPreview) {
    selectionMode = false;
    selectedFiles.clear();
    selectedTrash.clear();
    selectionAnchor = undefined;
    loaded = { folder: 6, file: 8, listing: 5 };
    fileFormOpen = false;
    catalogFault = false;
  }
}

function decorateIcon(button, icon) {
  button.prepend(demoIcon(icon));
  return button;
}

function iconControl(label, icon, key, handler, domId) {
  const control = demoButton("", key, handler, "button icon-button quiet", domId);
  control.setAttribute("aria-label", label);
  control.title = label;
  control.append(demoIcon(icon));
  return control;
}

function renderWorkspace(path, query) {
  workspacePath = path;
  const isPreview = path.startsWith("/files/");
  const preview = isPreview ? ownedFile(path.slice(7)) : null;
  const isFolder = path.startsWith("/folders/");
  const requestedFolder = isFolder ? path.slice(9) : preview?.parent ?? "";
  const fallbackSearch = isPreview && history.state?.returnTo?.startsWith("/search?");
  const isKnown = isFolder || isPreview || ["/files", "/search", "/shares", "/trash"].includes(path);
  const routeFolder = requestedFolder && getDirectory(requestedFolder);
  const retryRoute = requestedFolder === "review" && routeFault;
  const missing = !isKnown || isPreview && (!preview || preview.deleted || preview.kind !== "file")
    || requestedFolder && (!routeFolder || routeFolder.deleted || routeFolder.kind !== "folder");
  folderId = requestedFolder;
  fileView = path === "/search" || fallbackSearch ? "search" : path === "/shares" ? "shares" : path === "/trash" ? "trash" : "files";
  catalogFault = query.get("retry") === "1" && !failedCatalogRoutes.has(currentRoute);
  if (fallbackSearch) query = new URLSearchParams(history.state.returnTo.split("?")[1]);
  if (fileView === "search") {
    searchText = query.get("q") || "";
    const from = query.get("from") || "/files";
    searchOrigin = /^\/(?:files|trash|shares|folders\/[a-z\d-]+)$/i.test(from) ? from : "/files";
  } else {
    searchText = "";
    searchOrigin = path.startsWith("/files/") ? folderPath(folderId) : path;
  }
  fileMenu = null;
  renderFileProfile();
  const heading = byId("admin-title");
  const description = byId("admin-description");
  const actions = byId("file-actions");
  const breadcrumbs = byId("breadcrumbs");
  breadcrumbs.replaceChildren();
  breadcrumbs.hidden = fileView !== "files" || !folderId || Boolean(missing) || retryRoute;
  const titles = { search: "Search results", shares: "Public links", trash: "Trash" };
  heading.textContent = missing || retryRoute ? "Location unavailable" : titles[fileView] || routeFolder?.name || "My files";
  description.textContent = ({
    search: "Find files and folders by name.", shares: "Manage links to your files.",
    trash: "Deleted files count toward storage until permanent cleanup releases their space.",
  })[fileView] || (folderId ? "" : "Browse and manage your cloud storage.");
  description.hidden = !description.textContent || !!missing;
  actions.replaceChildren();
  byId("sidebar-actions").replaceChildren();
  for (const link of fileNav.querySelectorAll("a")) {
    const active = link.hash === "#" + (fileView === "search" ? searchOrigin : "/" + fileView);
    if (active) link.setAttribute("aria-current", "page");
    else link.removeAttribute("aria-current");
  }
  if (missing || retryRoute) {
    const panel = element("div", "solid-panel fact-panel");
    const error = element("p", "", missing ? "This file or folder is unavailable." : "Could not read the demo folder on the first attempt.");
    error.setAttribute("role", "status");
    panel.append(error);
    if (retryRoute && !missing) panel.append(demoButton("Retry", "files.route.retry", () => {
      routeFault = false;
      renderRoute(currentRoute);
    }, "button", "route-retry"));
    panel.append(demoButton("Back to files", "files.route.home", () => goRoute("/files", { replace: true }), "button", "route-home"));
    filesPage.replaceChildren(panel);
    return;
  }

  if (!breadcrumbs.hidden) {
    for (const item of [{ id: "", name: "My files" }, ...breadcrumbsFor(folderId)]) {
      if (item.id === folderId) {
        const crumb = element("span", "", item.name);
        crumb.setAttribute("aria-current", "page");
        breadcrumbs.append(crumb);
      } else {
        const crumb = demoButton(item.name, "files.crumb." + (item.id || "root"), () => goRoute(folderPath(item.id)), "crumb");
        crumb.dataset.dropFolder = item.id;
        breadcrumbs.append(crumb, element("span", "muted", "/"));
      }
    }
  }

  const search = element("form", "catalog-search");
  search.id = "search-form";
  search.method = "dialog";
  search.setAttribute("role", "search");
  const input = inventory(element("input"), "files.search");
  Object.assign(input, { id: "global-search", type: "search", placeholder: "Search files and folders", maxLength: 255, value: searchText, autocomplete: "off" });
  input.setAttribute("aria-label", "Search files and folders");
  input.setAttribute("aria-keyshortcuts", "/");
  const inputWrap = element("span", "search-wrap");
  inputWrap.append(demoIcon("search"), input);
  search.append(inputWrap);
  search.addEventListener("submit", event => { event.preventDefault(); searchWorkspace(input.value); });
  input.addEventListener("input", () => {
    clearTimeout(searchTimer);
    searchTimer = setTimeout(() => searchWorkspace(input.value), 250);
  });
  input.addEventListener("keydown", event => {
    if (event.key === "Escape" && fileView === "search") {
      event.preventDefault();
      goRoute(searchOrigin, { focus: false });
      byId("global-search")?.focus();
    }
  });

  const picker = inventory(element("input"), "files.upload.picker");
  Object.assign(picker, { id: "file-input", type: "file", multiple: true, hidden: true, tabIndex: -1 });
  const uploadParent = folderId;
  const uploadOwner = currentOwner();
  picker.addEventListener("change", () => {
    if (picker.files.length && currentOwner() === uploadOwner) beginTransfers([...picker.files], uploadParent);
    picker.value = "";
  });
  const primary = folderButtons(false);
  const sidebar = byId("sidebar-actions");
  if (fileView === "files") actions.append(...primary);
  else sidebar.append(...folderButtons(true));
  const body = element("div", "catalog-viewport");
  body.id = "drop-zone";
  catalogViewport = body;
  const dropHint = element("p", "drop-hint");
  dropHint.id = "drop-hint";
  dropHint.hidden = true;
  dropHint.setAttribute("role", "status");
  const transferRoot = element("section", "solid-panel transfers");
  transferRoot.id = "upload-panel";
  filesPage.replaceChildren(search, picker, dropHint, body, transferRoot);
  bindFileDrop();
  renderWorkspaceContent();
  renderTransfers();
  installIcons(document);
  if (preview) {
    previewOrigin = history.state?.returnTo || folderPath(folderId);
    openFilePreview(preview, previewOrigin);
  }
}

function renderFileProfile() {
  const account = demoSession?.account;
  if (!account) return;
  byId("profile-initial").textContent = account.email[0].toUpperCase();
  byId("profile-email").textContent = byId("profile-email").title = account.email;
  const usage = accountStorageUsed(account);
  byId("profile-usage").textContent = bytes(usage) + " used" + (account.quota === null ? " · Unlimited" : " of " + bytes(account.quota));
  const progress = byId("profile-progress");
  progress.hidden = !account.quota;
  if (account.quota) progress.value = Number(100n * usage / account.quota);
}

function searchWorkspace(value) {
  clearTimeout(searchTimer);
  value = value.trim();
  if (!value) {
    if (fileView === "search") {
      goRoute(searchOrigin, { replace: true, focus: false });
      byId("global-search")?.focus();
    }
    return;
  }
  const route = "/search?" + new URLSearchParams({ q: value, from: searchOrigin });
  if (fileView === "search" && workspacePath === "/search") {
    currentRoute = route;
    history.replaceState(null, "", "#" + route);
    searchText = value;
    loaded.listing = 5;
    renderWorkspaceContent();
  } else {
    goRoute(route, { focus: false });
    const input = byId("global-search");
    input.focus();
    input.setSelectionRange?.(input.value.length, input.value.length);
  }
}

function folderButtons(sidebar) {
  const context = sidebar ? "sidebar" : "directory";
  const make = demoButton("New folder", "files.folder.new." + context, () => {
    if (sidebar) goRoute(searchOrigin.startsWith("/folders/") ? searchOrigin : "/files");
    closeDrawer(false);
    fileFormOpen = !fileFormOpen;
    renderWorkspaceContent();
    byId("new-folder-name")?.focus();
  });
  const upload = demoButton("Upload files", "files.upload." + context, () => {
    if (sidebar) goRoute(searchOrigin.startsWith("/folders/") ? searchOrigin : "/files");
    closeDrawer(false);
    byId("file-input").click();
  }, "button primary");
  if (sidebar) { make.id = "new-folder"; upload.id = "upload"; }
  else { make.dataset.directoryAction = "new-folder"; upload.dataset.directoryAction = "upload"; }
  return [decorateIcon(make, "folder-plus"), decorateIcon(upload, "upload")];
}

function validName(value) {
  const name = value.trim().normalize("NFC");
  return name && [...name].length <= 255 && ![".", ".."].includes(name) && !/[\/\\\u0000-\u001f]/.test(name) && !name.endsWith(".") ? name : "";
}

function conflictingName(parent, name, item) {
  return activeItems().some(other => other !== item && other.parent === parent && other.name.toLowerCase() === name.toLowerCase());
}

function folderForm() {
  const form = element("form", "solid-panel inline-editor");
  form.id = "new-folder-form";
  form.method = "dialog";
  const name = demoField("Folder name", "files.folder.name", { id: "new-folder-name", required: true, maxLength: 255 });
  const submit = inventory(element("button", "button primary", "Create"), "files.folder.create");
  submit.type = "submit";
  const cancel = demoButton("Cancel", "files.folder.cancel", () => {
    fileFormOpen = false;
    renderWorkspaceContent();
    document.querySelector('[data-directory-action="new-folder"]').focus();
  }, "button", "new-folder-cancel");
  const error = element("p", "notice is-error");
  error.hidden = true;
  error.setAttribute("role", "alert");
  form.append(name.wrapper, submit, cancel, error);
  form.addEventListener("submit", event => {
    event.preventDefault();
    const label = validName(name.control.value);
    const message = !label ? "Enter a valid folder name." : conflictingName(folderId, label) ? "An item already uses this name." : "";
    if (message) {
      notice(error, message, "error");
      name.control.focus();
      return;
    }
    const item = demoFolder("folder-" + nextDemoId++, label, folderId);
    item.owner = currentOwner();
    catalogItems.splice(catalogItems.indexOf(item), 1);
    catalogItems.unshift(item);
    fileFormOpen = false;
    renderWorkspaceContent();
    document.querySelector('[data-directory-action="new-folder"]').focus();
    status("Created " + label + ".", "success");
  });
  return form;
}

function listToggle() {
  const button = iconControl("List view", "list", "files.layout", () => {
    useList = !useList;
    try { localStorage.setItem("gce.prototype.layout", useList ? "list" : "grid"); } catch { /* Optional preference. */ }
    renderWorkspaceContent();
    byId("view-toggle").focus();
  }, "view-toggle");
  button.setAttribute("aria-pressed", String(useList));
  return button;
}

function renderWorkspaceContent() {
  if (!catalogViewport?.isConnected) return;
  closeFileMenu(false);
  if (fileView === "files") renderDirectory();
  else renderCatalog();
  installIcons(catalogViewport);
}

function visibleDirectoryItems() {
  return ["folder", "file"].flatMap(kind => activeItems().filter(item => item.parent === folderId && item.kind === kind).slice(0, loaded[kind]));
}

function renderDirectory() {
  const bar = element("div", "directory-tools");
  const controls = element("div", "inline-actions");
  const selection = iconControl("Select items", "list-checks", "files.selection.toggle", () => {
    selectionMode = !selectionMode;
    if (!selectionMode) { selectedFiles.clear(); selectionAnchor = undefined; }
    renderWorkspaceContent();
    byId("selection-toggle").focus();
  }, "selection-toggle");
  selection.setAttribute("aria-pressed", String(selectionMode));
  controls.append(listToggle(), selection);
  bar.append(element("span", "muted", "Directory view"), controls);
  const contents = [bar];
  if (fileFormOpen) contents.push(folderForm());
  if (selectionMode) {
    const tools = element("div", "selection-bar solid-panel");
    tools.setAttribute("role", "group");
    tools.setAttribute("aria-label", "Selected items");
    const count = element("span", "", selectedFiles.size + " selected");
    count.setAttribute("role", "status");
    tools.append(count, demoButton("Select loaded", "files.selection.all", selectLoaded, "button", "select-loaded"));
    for (const [action, label] of [["move","Move"],["delete","Move to Trash"]]) {
      const button = demoButton(label, "files.selection." + action, event => {
        openItemDialog("batch-" + action, [...selectedFiles].map(ownedFile).filter(Boolean), event.currentTarget);
      }, "button", "selection-" + action);
      button.disabled = !selectedFiles.size;
      tools.append(button);
    }
    contents.push(tools);
  }
  const browser = element("div", "file-browser");
  browser.id = "file-browser";
  browser.dataset.shortcutInventoryIds = "files.shortcut.delete files.shortcut.clear-selection";
  if (useList) browser.classList.add("view-list");
  let found = false;
  for (const kind of ["folder", "file"]) {
    const items = activeItems().filter(item => item.kind === kind && item.parent === folderId);
    const errorKey = folderId + ":" + kind;
    if (!items.length && !directoryFaults.has(errorKey)) continue;
    found = true;
    const block = element("section", "directory-section");
    const header = element("header", "section-header");
    header.append(element("h2", "", kind === "folder" ? "Folders" : "Files"), element("span", "muted", String(items.length)));
    block.append(header);
    if (directoryFaults.has(errorKey)) {
      const retry = demoButton("Retry " + kind + "s", "files." + kind + ".retry", () => {
        directoryFaults.delete(errorKey);
        renderWorkspaceContent();
        byId(kind + "-list")?.querySelector("button")?.focus();
      }, "button", kind + "-retry");
      block.append(element("p", "notice is-error", "Could not load " + kind + "s."), retry);
    } else {
      const list = element("div", "file-grid");
      list.id = kind + "-list";
      list.append(...items.slice(0, loaded[kind]).map(fileCard));
      block.append(list);
      if (items.length > loaded[kind]) block.append(demoButton("Show more " + kind + "s", "files." + kind + ".more", () => {
        const offset = loaded[kind];
        loaded[kind] += kind === "folder" ? 6 : 8;
        renderWorkspaceContent();
        byId(kind + "-list").children[offset]?.querySelector("button")?.focus();
      }, "button", kind + "-more"));
    }
    browser.append(block);
  }
  if (!found) browser.append(element("p", "admin-empty solid-panel", "This folder is empty."));
  contents.push(browser);
  catalogViewport.replaceChildren(...contents);
}

function fileCard(item) {
  const card = element("article", "file-card");
  card.dataset.id = item.id;
  card.dataset.moveKind = item.kind;
  card.dataset.dragInventoryId = `files.drag.move.${item.kind}.${item.id}`;
  if (item.kind === "folder") card.dataset.dropFolder = item.id;
  card.draggable = true;
  const thumb = element("span", "file-art");
  if (!useList && item.format === "image" && imageSource(item)) {
    const image = element("img");
    Object.assign(image, { src: imageSource(item), alt: "", loading: "lazy", decoding: "async" });
    thumb.append(image);
  } else thumb.append(demoIcon(item.kind === "folder" ? "folder-closed" : item.format === "image" ? "image" : "file-text"));
  const text = element("div", "file-identity");
  const label = inventory(element("button", "card-open", item.name), `files.card.open.${item.kind}.${item.id}`);
  label.type = "button";
  card.addEventListener("click", event => {
    if (event.target.closest(".file-card-actions, .file-context") ||
        item.kind === "folder" && !label.contains(event.target)) return;
    if (selectionMode || event.ctrlKey || event.metaKey || event.shiftKey) {
      selectCard(item, event.shiftKey);
      findCardButton(item.id)?.focus();
    } else openWorkspaceItem(item);
  });
  label.title = item.name;
  if (item.kind === "file" && ["image","pdf"].includes(item.format)) label.setAttribute("aria-label", "Preview " + item.name);
  if (selectionMode) label.setAttribute("aria-pressed", String(selectedFiles.has(item.id)));
  const meta = [item.kind === "folder" ? "Folder" : bytes(item.size)];
  if (useList) meta.push(demoDate(item.created));
  text.append(label, element("small", "muted", meta.join(" · ")));
  const more = iconControl("Actions for " + item.name, "ellipsis", `files.card.menu.${item.kind}.${item.id}`, event => openFileMenu(item, event.currentTarget));
  more.classList.add("file-card-actions");
  more.dataset.action = "menu";
  more.setAttribute("aria-haspopup", "menu");
  more.setAttribute("aria-controls", "file-menu");
  more.setAttribute("aria-expanded", "false");
  if (selectedFiles.has(item.id)) card.classList.add("is-selected");
  card.append(thumb, text, more);
  return card;
}

function findCardButton(id) {
  return catalogViewport?.querySelector(`[data-id="${CSS.escape(id)}"] .card-open`);
}

function restorePreviewFocus() {
  if (!previewReturnFocus) return false;
  const id = previewReturnFocus;
  previewReturnFocus = undefined;
  const item = ownedFile(id);
  let target = findCardButton(id) || (item && catalogViewport?.querySelector(`[data-object-path="${objectPath(item)}"]`));
  if (!target && fileView === "files" && item && !item.deleted && item.parent === folderId) {
    const position = activeItems().filter(object => object.parent === folderId && object.kind === item.kind).indexOf(item);
    if (position >= loaded[item.kind]) {
      loaded[item.kind] = position + 1;
      renderWorkspaceContent();
      target = findCardButton(id);
    }
  }
  target?.focus({ preventScroll: true });
  target?.scrollIntoView({ block: "nearest", inline: "nearest" });
  return Boolean(target);
}

function selectCard(item, range) {
  selectionMode = true;
  const items = visibleDirectoryItems();
  const index = items.indexOf(item);
  const anchor = items.findIndex(other => other.id === selectionAnchor);
  if (range && anchor >= 0) {
    for (const object of items.slice(Math.min(index, anchor), Math.max(index, anchor) + 1)) selectedFiles.add(object.id);
  } else {
    if (selectedFiles.has(item.id)) selectedFiles.delete(item.id);
    else selectedFiles.add(item.id);
    selectionAnchor = item.id;
  }
  renderWorkspaceContent();
}

function selectLoaded() {
  selectionMode = true;
  for (const item of visibleDirectoryItems()) selectedFiles.add(item.id);
  renderWorkspaceContent();
  byId("select-loaded")?.focus();
}

function openWorkspaceItem(item) {
  goRoute(objectPath(item), { state: { returnTo: currentRoute, opener: item.id } });
}

function openFileMenu(item, trigger) {
  if (fileMenuTrigger === trigger) { closeFileMenu(); return; }
  closeFileMenu(false);
  const menu = element("div", "file-context solid-panel");
  menu.id = "file-menu";
  menu.setAttribute("role", "menu");
  menu.setAttribute("aria-label", "Item actions");
  for (const [action, label] of [["download","Download"],["share","Share"],["rename","Rename"],["move","Move"],["delete","Delete"]]) {
    if (item.kind === "folder" && ["download","share"].includes(action)) continue;
    const button = demoButton(label, "files.menu." + action, () => {
      closeFileMenu();
      if (action === "download") downloadDemoFile(item);
      else openItemDialog(action, [item], trigger);
    }, "button quiet");
    button.dataset.menuAction = action;
    button.setAttribute("role", "menuitem");
    menu.append(button);
  }
  if (innerHeight - trigger.getBoundingClientRect().bottom < 245 && trigger.getBoundingClientRect().top > 245) menu.classList.add("opens-up");
  trigger.closest(".file-card").classList.add("menu-open");
  trigger.setAttribute("aria-expanded", "true");
  trigger.after(menu);
  fileMenu = menu;
  fileMenuTrigger = trigger;
  menu.firstElementChild.focus();
  menu.addEventListener("keydown", event => {
    if (["Escape", "Tab"].includes(event.key)) {
      if (event.key === "Escape") event.preventDefault();
      event.stopPropagation();
      closeFileMenu();
    }
    if (["ArrowDown", "ArrowUp"].includes(event.key)) {
      event.preventDefault();
      const items = [...menu.children];
      const index = items.indexOf(document.activeElement);
      items[(index + (event.key === "ArrowDown" ? 1 : -1) + items.length) % items.length].focus();
    }
  });
}

function closeFileMenu(restore = true) {
  if (!fileMenu) return;
  const trigger = fileMenuTrigger;
  fileMenu.remove();
  trigger.setAttribute("aria-expanded", "false");
  trigger.closest(".file-card")?.classList.remove("menu-open");
  fileMenu = fileMenuTrigger = null;
  if (restore && trigger.isConnected) trigger.focus();
}

document.addEventListener("click", event => {
  if (fileMenu && !fileMenu.contains(event.target) && !fileMenuTrigger.contains(event.target)) closeFileMenu(false);
});

function bindFileDrop() {
  const dropZone = byId("drop-zone");
  dropZone.dataset.dragInventoryId = "files.drag.upload";
  function markTarget(event) {
    if (fileView !== "files" || (!dragItemId && !event.dataTransfer.types.includes("Files"))) return;
    event.preventDefault();
    const target = event.target.closest("[data-drop-folder]");
    const destination = target?.dataset.dropFolder ?? folderId;
    document.querySelector(".drop-target")?.classList.remove("drop-target");
    target?.classList.add("drop-target");
    const hint = byId("drop-hint");
    hint.hidden = false;
    hint.textContent = (dragItemId ? "Move to " : "Upload to ") + displayPath(destination);
  }
  function drop(event) {
    if (fileView !== "files") return;
    event.preventDefault();
    const destination = event.target.closest("[data-drop-folder]")?.dataset.dropFolder ?? folderId;
    const item = ownedFile(dragItemId);
    let message = "";
    if (item) message = moveObject(item, destination);
    else if (event.dataTransfer.files.length) beginTransfers([...event.dataTransfer.files], destination);
    clearDrop();
    renderWorkspaceContent();
    if (item) status(message || ("Moved " + item.name + "."), message ? "error" : "success");
  }
  dropZone.addEventListener("dragstart", event => {
    const card = event.target.closest(".file-card");
    if (!card || event.target.closest(".file-context")) return;
    dragItemId = card.dataset.id;
    event.dataTransfer.setData("text/plain", dragItemId);
    event.dataTransfer.effectAllowed = "move";
    card.classList.add("is-dragging");
  });
  dropZone.addEventListener("dragover", markTarget);
  dropZone.addEventListener("drop", drop);
  dropZone.addEventListener("dragend", clearDrop);
  byId("breadcrumbs").ondragover = markTarget;
  byId("breadcrumbs").ondrop = drop;
}
function clearDrop() {
  dragItemId = null;
  document.querySelector(".drop-target")?.classList.remove("drop-target");
  document.querySelector(".is-dragging")?.classList.remove("is-dragging");
  if (byId("drop-hint")) byId("drop-hint").hidden = true;
}

for (const eventType of ["dragover", "drop"]) {
  document.addEventListener(eventType, event => {
    if (event.dataTransfer.types.includes("Files")) event.preventDefault();
  });
}

document.addEventListener("keydown", event => {
  if (byId("files-page").hidden || workDialog.open || drawer.open || fileMenu || event.target.closest("input,select,textarea,a,[contenteditable]")) return;
  if (event.key === "/") {
    event.preventDefault();
    byId("global-search")?.focus();
  }
  if (fileView !== "files") return;
  if (event.key.toLowerCase() === "a" && (event.ctrlKey || event.metaKey)) { event.preventDefault(); selectLoaded(); }
  if (event.key === "Escape" && selectionMode) {
    selectionMode = false;
    selectedFiles.clear();
    renderWorkspaceContent();
    byId("selection-toggle")?.focus();
  }
  const focused = ownedFile(event.target.closest(".file-card")?.dataset.id);
  const items = selectedFiles.size ? [...selectedFiles].map(ownedFile).filter(Boolean) : focused ? [focused] : [];
  if (event.key === "F2" && items.length === 1) { event.preventDefault(); openItemDialog("rename", items, event.target); }
  if (event.key === "Delete" && items.length) { event.preventDefault(); openItemDialog(items.length === 1 ? "delete" : "batch-delete", items, event.target); }
});

function moveObject(item, destination, restore = false) {
  const target = destination && ownedFile(destination);
  if (destination && (!target || target.deleted || target.kind !== "folder")) return "Destination folder is unavailable.";
  if (!restore && item.parent === destination) return "Choose a different destination.";
  if (destination === item.id || breadcrumbsFor(destination).includes(item)) return "A folder cannot be moved into itself or a descendant.";
  if (conflictingName(destination, item.name, item)) return "An item already uses this name in the destination.";
  item.parent = destination;
  return "";
}

function isDescendant(item, id) {
  return item.id === id || breadcrumbsFor(item.parent).some(parent => parent.id === id);
}

function trashObject(item) {
  const now = new Date().toISOString();
  for (const child of activeItems().filter(candidate => isDescendant(candidate, item.id))) {
    child.oldPath = fiscalPath(child);
    child.deleted = now;
    child.deletedBy = item.id;
    for (const share of publicShares) if (share.item === child.id) share.revoked = true;
  }
}

function renderCatalog() {
  const result = element("section", "catalog-section");
  const controls = element("div", "inline-actions");
  const list = element("ul", "catalog-results solid-panel");
  list.id = "catalog-results";
  let values = [];
  if (fileView === "search") {
    const terms = searchText.toLowerCase().split(" ");
    values = activeItems().filter(item => terms.every(term => item.name.toLowerCase().includes(term)));
    const count = element("p", "muted", values.length ? `${Math.min(loaded.listing, values.length)} of ${values.length} matches` : "No results.");
    count.setAttribute("role", "status");
    controls.append(count);
    list.append(...values.slice(0, loaded.listing).map(searchRow));
  } else if (fileView === "shares") {
    values = publicShares.filter(share => shareActive(share) && isOwned(findFile(share.item)));
    list.append(...values.slice(0, loaded.listing).map(shareRow));
  } else {
    values = catalogItems.filter(item => item.deleted && isOwned(item));
    const selectable = values.slice(0, loaded.listing).filter(item => !item.cleaning).slice(0, 100);
    if (selectable.length) {
      const allSelected = selectable.every(item => selectedTrash.has(item.id));
      const select = demoButton(allSelected ? "Clear selection" : "Select loaded", "trash.select-loaded", () => {
        for (const item of selectable) {
          if (allSelected) selectedTrash.delete(item.id);
          else selectedTrash.add(item.id);
        }
        renderWorkspaceContent();
        byId("trash-select-all")?.focus();
      }, "button", "trash-select-all");
      select.setAttribute("aria-pressed", String(allSelected));
      controls.append(select);
    }
    const selected = values.filter(item => selectedTrash.has(item.id) && !item.cleaning);
    if (selected.length) controls.append(demoButton(`Delete selected (${selected.length})`, "trash.delete-selected", event => confirmPurge(selected, event.currentTarget)));
    if (values.length) {
      const empty = demoButton("Empty trash", "trash.empty", event => confirmPurge(values.filter(item => !item.cleaning), event.currentTarget, true));
      empty.disabled = values.every(item => item.cleaning);
      controls.append(empty);
    }
    list.append(...values.slice(0, loaded.listing).map(trashRow));
  }
  if (controls.childElementCount) result.append(controls);
  if (values.length) result.append(list);
  else result.append(element("p", "admin-empty solid-panel", ({ search:"No matching files or folders.", shares:"No active public links.", trash:"Trash is empty." })[fileView]));
  if (values.length > loaded.listing || catalogFault) {
    if (catalogFault) result.append(element("p", "notice is-error", "Could not load the next demo results."));
    const more = demoButton(catalogFault ? "Retry" : "Show more", "catalog.more." + fileView, () => {
      if (catalogFault) failedCatalogRoutes.add(currentRoute);
      catalogFault = false;
      const offset = loaded.listing;
      const view = fileView;
      const route = currentRoute;
      more.disabled = true;
      more.textContent = "Loading…";
      list.setAttribute("aria-busy", "true");
      setTimeout(() => {
        if (currentRoute !== route || view !== fileView || !more.isConnected) return;
        loaded.listing += 5;
        renderWorkspaceContent();
        catalogViewport.querySelectorAll(".catalog-row")[offset]?.querySelector("button,a,input")?.focus();
      }, 200);
    }, "button", "catalog-more");
    result.append(more);
  }
  catalogViewport.replaceChildren(result);
}

function catalogRow(name, meta, ...actions) {
  const row = element("li", "catalog-row");
  const info = element("div", "catalog-row-info");
  info.append(name, element("small", "muted", meta));
  const toolbar = element("div", "inline-actions");
  toolbar.append(...actions);
  row.append(info, toolbar);
  return row;
}

function searchRow(item) {
  const name = demoButton(item.name, `search.open.${item.kind}.${item.id}`, () => openWorkspaceItem(item), "catalog-row-name");
  name.dataset.objectPath = objectPath(item);
  const duplicate = activeItems().some(other => other !== item && other.name === item.name);
  if (duplicate) name.setAttribute("aria-label", item.name + " · " + item.id);
  const parent = demoButton("Open containing folder", `search.parent.${item.kind}.${item.id}`, () => goRoute(folderPath(item.parent)));
  parent.setAttribute("aria-label", "Open containing folder for " + item.name);
  return catalogRow(name, displayPath(item.parent) + (duplicate ? " · " + item.id : ""), parent);
}

function shareRow(share) {
  const file = findFile(share.item);
  const title = demoLink(file.name, "/s/" + share.id, null, "catalog-row-name");
  const revoke = demoButton("Revoke", "shares.revoke." + share.id, event => openItemDialog("revoke", [file], event.currentTarget, share));
  revoke.setAttribute("aria-label", "Revoke link for " + file.name);
  return catalogRow(title, "Expires " + demoDate(share.expires) + " · Created " + demoDate(share.created), revoke);
}

function trashRow(item) {
  const name = element("strong", "", item.name);
  if (item.cleaning) return catalogRow(name, item.oldPath, element("span", "muted", "Cleaning up…"));
  const activeUntil = Date.parse(item.deleted) + 7 * 86400000;
  const meta = item.oldPath + " · Deleted " + demoDate(item.deleted) + (activeUntil <= Date.now() ? " · Retention ended" : " · Retained until " + demoDate(activeUntil));
  const restore = demoButton("Restore", `trash.restore.${item.kind}.${item.id}`, event => openItemDialog("restore", [item], event.currentTarget));
  restore.setAttribute("aria-label", "Restore " + item.name);
  restore.hidden = activeUntil <= Date.now();
  const purge = demoButton("Delete permanently", `trash.purge.${item.kind}.${item.id}`, event => confirmPurge([item], event.currentTarget));
  purge.setAttribute("aria-label", "Delete permanently: " + item.name);
  const checkbox = inventory(element("input"), `trash.select.${item.kind}.${item.id}`);
  checkbox.type = "checkbox";
  checkbox.checked = selectedTrash.has(item.id);
  checkbox.setAttribute("aria-label", "Select " + item.name);
  checkbox.addEventListener("change", () => {
    if (checkbox.checked && selectedTrash.size >= 100) {
      checkbox.checked = false;
      status("Select up to 100 items.", "error");
      return;
    }
    if (checkbox.checked) selectedTrash.add(item.id);
    else selectedTrash.delete(item.id);
    renderWorkspaceContent();
    catalogViewport.querySelector(`[data-inventory-id="${checkbox.dataset.inventoryId}"]`)?.focus();
  });
  const check = element("label", "catalog-check");
  check.append(checkbox);
  return catalogRow(name, meta, check, restore, purge);
}

function openItemDialog(mode, items, trigger, share) {
  const item = items[0];
  if (!item) return;
  const batch = mode.startsWith("batch-");
  const noun = batch ? items.length + " items" : item.kind;
  const titles = {
    rename: "Rename " + noun, move: "Move " + noun, delete: "Delete " + noun,
    restore: "Restore " + noun, share: "Share file", revoke: "Revoke public link",
    "batch-move": "Move " + noun, "batch-delete": "Move " + noun + " to Trash",
  };
  const labels = {
    rename: "Rename", move: "Move here", delete: "Delete", restore: "Restore",
    share: "Create link", revoke: "Revoke", "batch-move": "Move here", "batch-delete": "Move to Trash",
  };
  const form = element("form", "admin-dialog-form");
  form.id = "item-form";
  form.method = "dialog";
  const error = element("p", "notice is-error");
  error.id = "item-error";
  error.hidden = true;
  error.setAttribute("role", "alert");
  const cancel = demoButton("Cancel", "item.cancel." + mode, () => dismissItem(), "button", "item-cancel");
  const submit = inventory(element("button", "button primary", labels[mode]), "item.submit." + mode);
  submit.type = "submit";
  submit.id = "item-submit";
  const durationOptions = [["3600","1 hour"],["86400","1 day"],["604800","7 days"],["2592000","30 days"],["7776000","90 days"]];
  let nameField;
  let durationField;
  let destination = folderId;
  let choosing = ["move", "batch-move"].includes(mode);
  let busy = false;
  let stop = false;
  const destinationRoot = element("div", "destination-picker");
  const moreLimit = { count: 5 };

  function dismissItem() {
    if (busy) {
      stop = true;
      cancel.disabled = true;
      return;
    }
    hideWorkDialog();
  }

  function paintDestination() {
    destinationRoot.replaceChildren();
    const path = element("p", "muted", displayPath(destination));
    path.id = "move-path";
    path.tabIndex = -1;
    destinationRoot.append(path);
    if (destination) {
      destinationRoot.append(demoButton("Parent folder", "item.destination.up", () => {
        destination = ownedFile(destination)?.parent || "";
        moreLimit.count = 5;
        paintDestination();
        byId("move-path").focus();
      }, "button quiet", "move-up"));
    }
    const choices = activeItems().filter(object => object.kind === "folder" && object.parent === destination
      && !items.some(candidate => candidate.kind === "folder" && isDescendant(object, candidate.id)));
    const list = element("ul", "destination-list");
    list.id = "move-list";
    for (const folder of choices.slice(0, moreLimit.count)) {
      const row = element("li");
      const button = demoButton(folder.name, "item.destination.folder." + folder.id, () => {
        destination = folder.id;
        moreLimit.count = 5;
        paintDestination();
        byId("move-path").focus();
      }, "button quiet move-folder");
      row.append(decorateIcon(button, "folder-closed"));
      list.append(row);
    }
    if (!choices.length) list.append(element("li", "muted", "No folders here."));
    destinationRoot.append(list);
    if (choices.length > moreLimit.count) destinationRoot.append(demoButton("Show more folders", "item.destination.more", () => {
      const offset = moreLimit.count;
      moreLimit.count += 5;
      paintDestination();
      byId("move-list").children[offset]?.querySelector("button")?.focus();
    }, "button", "move-more"));
    if (mode === "restore") submit.textContent = "Restore here";
    else submit.disabled = items.every(candidate => candidate.parent === destination);
    installIcons(destinationRoot);
  }

  if (mode === "rename") {
    nameField = demoField("Name", "item.rename.name", { id: "rename-name", value: item.name, required: true, maxLength: 255 });
    form.append(nameField.wrapper);
  }
  if (mode === "share") {
    durationField = demoField("Link expires after", "item.share.duration", { id: "share-duration", value: "604800" }, durationOptions);
    form.append(durationField.wrapper);
  }
  if (mode === "restore") {
    const choose = demoButton("Choose destination", "item.restore.destination", () => {
      choosing = true;
      destination = "";
      paintDestination();
      byId("move-path").focus();
    }, "button", "restore-location");
    form.append(choose);
  }
  if (["delete","batch-delete"].includes(mode)) form.append(element("p", "muted", "Items can be restored from Trash. Their public links will be revoked."));
  if (mode === "revoke") form.append(element("p", "muted", "Anyone with the public URL will lose access."));
  form.append(destinationRoot, error, modalButtons(cancel, submit));
  if (choosing) paintDestination();
  showWorkDialog(titles[mode], batch ? "Selected items" : item.name, form, {
    trigger, dismiss: dismissItem, focus: nameField?.control || cancel,
  });
  nameField?.control.select();

  form.addEventListener("submit", async event => {
    event.preventDefault();
    if (busy) return;
    if (mode === "rename") {
      const name = validName(nameField.control.value);
      if (!name || conflictingName(item.parent, name, item)) {
        notice(error, "Enter a valid, unused name.", "error");
        return;
      }
      if (item.name === name) { notice(error, "Change the name before saving.", "error"); return; }
      item.name = name;
      finish("Renamed to " + name + ".");
      return;
    }
    if (mode === "share") {
      const now = Date.now();
      const link = { id: "demo-share-" + nextDemoId++, item: item.id, created: isoTime(now), expires: isoTime(now + Number(durationField.control.value) * 1000) };
      publicShares.unshift(link);
      showShareResult(link, item);
      return;
    }
    if (mode === "revoke") {
      share.revoked = true;
      finish("Public link revoked.");
      return;
    }
    if (mode === "restore") {
      const original = item.parent;
      const errorText = moveObject(item, choosing ? destination : original, true);
      if (errorText) {
        if (!choosing && original && (!ownedFile(original) || ownedFile(original).deleted)) {
          choosing = true;
          destination = "";
          paintDestination();
        }
        notice(error, errorText + (choosing ? " Choose a destination to continue." : ""), "error");
        return;
      }
      for (const child of catalogItems.filter(object => object === item || object.deletedBy === item.id)) {
        delete child.deleted;
        delete child.deletedBy;
        delete child.oldPath;
      }
      selectedTrash.delete(item.id);
      finish("Restored " + item.name + ".");
      return;
    }

    busy = true;
    form.setAttribute("aria-busy", "true");
    submit.disabled = true;
    if (batch) cancel.textContent = "Stop after current item";
    else cancel.disabled = true;
    let done = 0;
    const rejected = [];
    for (const object of items) {
      if (stop || !workDialog.open || !form.isConnected) break;
      await new Promise(resolve => setTimeout(resolve, batch ? 180 : 120));
      if (!workDialog.open || !form.isConnected) break;
      if (mode.endsWith("move")) {
        const problem = moveObject(object, destination);
        if (problem) { rejected.push(object.name + " · " + problem); continue; }
      } else if (!object.deleted) trashObject(object);
      done++;
      selectedFiles.delete(object.id);
    }
    if (!workDialog.open || !form.isConnected) return;
    busy = false;
    form.setAttribute("aria-busy", "false");
    if (rejected.length && !batch) {
      notice(error, rejected[0], "error");
      cancel.disabled = submit.disabled = false;
      return;
    }
    const result = mode.endsWith("move") ? "Moved" : "Moved to Trash";
    const message = batch ? `${result} ${done} of ${items.length} items.` : `${result} ${item.name}.`;
    finish(message + (rejected.length ? " " + rejected.slice(0, 5).join(" ") : ""), rejected.length || !done ? "error" : "success");
  });

  function finish(message, tone = "success") {
    hideWorkDialog();
    renderWorkspaceContent();
    renderFileProfile();
    (findCardButton(item.id) || byId("admin-title")).focus({ preventScroll: true });
    status(message, tone);
  }
}

function showShareResult(share, file) {
  const body = element("div", "admin-dialog-form");
  const link = new URL(location.href);
  link.hash = "/s/" + share.id;
  const field = demoField("Public link", "share.result.link", { id: "share-link", value: link.href, readOnly: true });
  const result = element("p", "muted");
  result.id = "share-feedback";
  result.setAttribute("role", "status");
  const copy = demoButton("Copy link", "share.result.copy", async () => {
    field.control.select();
    try {
      if (navigator.clipboard?.writeText) await navigator.clipboard.writeText(field.control.value);
      else if (!document.execCommand("copy")) throw new Error();
      result.textContent = "Link copied.";
    } catch { result.textContent = "Copy the selected link using your keyboard."; }
  }, "button", "share-copy");
  const done = demoButton("Done", "share.result.done", () => hideWorkDialog(), "button primary", "share-done");
  body.append(field.wrapper, element("p", "muted", "Expires " + demoDate(share.expires)), result,
    demoLink("Open public download", "/s/" + share.id), modalButtons(copy, done));
  showWorkDialog("Public link created", file.name, body, {
    closeId: "share-close", closeLabel: "Close share dialog", closeInventory: "share.result.close",
    focus: field.control,
  });
  field.control.select();
}

function confirmPurge(items, trigger, all = false) {
  if (!items.length) return;
  const body = element("div", "admin-dialog-form");
  const cancel = demoButton("Cancel", "trash.dialog.cancel", () => hideWorkDialog(), "button", "trash-cancel");
  const confirm = demoButton("Delete permanently", "trash.dialog.confirm", () => {
    confirm.disabled = cancel.disabled = true;
    const purge = catalogItems.filter(object => object.deleted && items.some(item => isDescendant(object, item.id)));
    for (const object of purge) {
      object.cleaning = true;
      selectedTrash.delete(object.id);
    }
    hideWorkDialog();
    renderWorkspaceContent();
    status("Cleanup started.");
    setTimeout(() => {
      for (const object of purge) {
        const index = catalogItems.indexOf(object);
        if (index >= 0) catalogItems.splice(index, 1);
        if (object.url?.startsWith("blob:")) URL.revokeObjectURL(object.url);
      }
      if (fileView === "trash" && workspacePath === "/trash" && currentPage === "/trash") {
        renderWorkspaceContent();
        status("Permanently deleted " + purge.length + (purge.length === 1 ? " item." : " items."), "success");
      }
      renderFileProfile();
    }, 750);
  }, "button primary", "trash-confirm");
  body.append(element("p", "muted", "These items and their contents can no longer be restored."), modalButtons(cancel, confirm));
  showWorkDialog(all ? "Empty trash?" : `Delete ${items.length} ${items.length === 1 ? "item" : "items"} permanently?`, "",
    body, { trigger, focus: cancel, hideClose: true });
}
