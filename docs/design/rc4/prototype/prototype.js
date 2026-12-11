"use strict";

const byId = id => document.getElementById(id);
const prototypeSprite = "/internal/web/static/vendor/lucide.svg";
const svgNamespace = "http://www.w3.org/2000/svg";
const routes = {
  "/admin": "Overview", "/admin/users": "Users", "/admin/storage": "Storage",
  "/admin/security": "Security", "/admin/audit": "Audit log",
};
const adminSections = {
  "/admin": "overview-page", "/admin/users": "users-page", "/admin/storage": "storage-page",
  "/admin/security": "security-page", "/admin/audit": "audit-page",
};
const fileNav = byId("file-nav");
const fileFooter = byId("file-sidebar-footer");
const pageSize = 20;
const MiB = 1024n ** 2n;
const GiB = 1024n ** 3n;
const maxQuota = 9223372036854775807n;
const instanceDefault = 25n * GiB;
const memoryLimit = 352n * MiB;
const dialog = byId("admin-dialog");
const dialogBody = byId("admin-dialog-body");
const dialogClose = byId("admin-dialog-close");
const drawer = byId("admin-drawer");
const drawerToggle = byId("admin-menu-toggle");
const drawerClose = byId("admin-drawer-close");
const adminNav = byId("admin-nav");
const desktopNav = adminNav.parentElement;
const sidebarFooter = desktopNav.querySelector(".admin-sidebar-footer");
const refreshButton = byId("refresh");
const filters = byId("account-filters");
const facets = byId("account-facets");
const rows = byId("account-rows");
const previous = byId("accounts-previous");
const next = byId("accounts-next");
const pageNumber = byId("accounts-page-number");

const names = [
  "alex", "amelia", "ben", "camila", "daniel", "elena", "elliot", "fatima",
  "freya", "hana", "isaac", "julian", "kai", "leah", "maya", "milo", "noah",
  "nora", "oliver", "oscar", "priya", "ravi", "sam", "sofia", "theo", "zoe",
];
const demoId = number => `075cac54-2da6-4970-96ae-${String(number).padStart(12, "0")}`;
const accounts = names.map((name, index) => {
  const quotas = [null, 50n * GiB, 10n * GiB, 0n, 23157242624n, 100n * GiB];
  const quota = index === 15 ? maxQuota : quotas[index % quotas.length];
  return {
    id: demoId(index + 1),
    email: `${name}@northstar.example`,
    role: [0, 7].includes(index) ? "admin" : "user",
    blocked: [2, 7, 17].includes(index),
    temporary: [4, 10, 23].includes(index),
    quota,
    used: quota === 0n ? 0n : BigInt(index % 5) * MiB,
  };
});
const demoProfile = accounts[0];
const reducedMotion = matchMedia("(prefers-reduced-motion: reduce)");
const mobileHeader = matchMedia("(max-width: 767px)");
let nextDemoId = accounts.length + 1;

const samples = [
  { memory: 159540379n, heap: 24316477n, mapped: 79222538n, cpuDelta: 2760000n, open: 7, inUse: 2, waitDelta: 0.12, goroutines: 38 },
  { memory: 161942313n, heap: 25165824n, mapped: 79822848n, cpuDelta: 3240000n, open: 8, inUse: 3, waitDelta: 0.11, goroutines: 42 },
  { memory: 157495296n, heap: 23592960n, mapped: 78643200n, cpuDelta: 2475000n, open: 7, inUse: 1, waitDelta: 0.18, goroutines: 37 },
];
let sampleIndex = 0;
let cumulativeCPU = 38724628109n;
let lastRefresh = new Date();
let poolWaits = 24;
let poolWaitTime = 1.42;
let currentPage = "/admin";
let currentRoute = "/admin";
let currentQuery = new URLSearchParams();
let demoSession;
let listPage = 1;
let listTimer;
let refreshTimer;
let exactQuotas = false;
let editor = null;
let statusMotion;
let routeMotion;
let mobileDisclosure;

function element(tag, className = "", content) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (content !== undefined) node.textContent = content;
  return node;
}

function installIcons(root) {
  for (const host of root.querySelectorAll("[data-icon]:empty")) {
    const svg = document.createElementNS(svgNamespace, "svg");
    svg.setAttribute("viewBox", "0 0 24 24");
    svg.setAttribute("fill", "none");
    svg.setAttribute("stroke", "currentColor");
    svg.setAttribute("stroke-width", "1.75");
    svg.setAttribute("stroke-linecap", "round");
    svg.setAttribute("stroke-linejoin", "round");
    svg.setAttribute("aria-hidden", "true");
    const use = document.createElementNS(svgNamespace, "use");
    use.setAttribute("href", prototypeSprite + "#" + host.dataset.icon);
    svg.append(use);
    host.append(svg);
  }
}

function bytes(value) {
  if (value === undefined) return "Unknown";
  if (value === null) return "Unlimited";
  const units = ["B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB"];
  let unit = 0;
  let divisor = 1n;
  while (unit < units.length - 1 && value >= divisor * 1024n) {
    divisor *= 1024n;
    unit++;
  }
  let hundredths = (100n * value + divisor / 2n) / divisor;
  if (unit < units.length - 1 && hundredths === 102400n) {
    unit++;
    hundredths = 100n;
  }
  const whole = (hundredths / 100n).toLocaleString("en-US");
  const fraction = String(hundredths % 100n).padStart(2, "0").replace(/0+$/, "");
  return `${whole}${fraction && "." + fraction} ${units[unit]}`;
}

const exactBytes = value => value == null ? bytes(value) : value.toLocaleString("en-US") + " B";
const roleName = role => role === "admin" ? "Administrator" : "User";
const decimal = new Intl.NumberFormat("en-US", { maximumFractionDigits: 2 });

function renderOverview() {
  const sample = samples[sampleIndex];
  const time = new Intl.DateTimeFormat("en-US", { hour: "numeric", minute: "2-digit", second: "2-digit" });
  const activeAdmins = accounts.filter(account => account.role === "admin" && !account.blocked).length;
  const tenthPercent = (1000n * sample.cpuDelta + 7500000n) / 15000000n;
  const values = {
    "memory-current": bytes(sample.memory),
    "memory-limit": "of " + bytes(memoryLimit),
    "cpu-utilization": `${tenthPercent / 10n}.${tenthPercent % 10n}%`,
    "total-accounts": accounts.length,
    "admin-count": accounts.filter(account => account.role === "admin").length,
    "active-admin-count": activeAdmins,
    "blocked-count": accounts.filter(account => account.blocked).length,
    "pool-open": sample.open,
    "pool-active": sample.inUse,
    "pool-idle": sample.open - sample.inUse,
    "pool-waits": poolWaits,
    "pool-wait-time": decimal.format(poolWaitTime) + " s",
    "last-refresh": "Sampled " + time.format(lastRefresh),
    heap: bytes(sample.heap),
    mapped: bytes(sample.mapped),
    goroutines: sample.goroutines,
    "cpu-time": (cumulativeCPU / 1000000n).toLocaleString("en-US") + " s",
  };
  for (const [id, value] of Object.entries(values)) byId(id).textContent = value;
  const progress = byId("memory-progress");
  progress.value = Number(1000n * sample.memory / memoryLimit) / 10;
  progress.setAttribute("aria-valuetext", `${bytes(sample.memory)} of ${bytes(memoryLimit)}`);
  const slots = Array.from({ length: 12 }, (_, slot) => {
    const className = slot < sample.inUse ? "busy" : slot < sample.open ? "idle" : "";
    return element("span", className);
  });
  byId("pool-slots").replaceChildren(...slots);
  const metrics = [
    ["Memory current", sample.memory], ["Memory limit", memoryLimit],
    ["Heap objects", sample.heap], ["Mapped memory", sample.mapped],
  ];
  byId("memory-details").replaceChildren(...metrics.map(([label, value]) => {
    const fact = element("div");
    fact.append(element("dt", "", label), element("dd", "", exactBytes(value)));
    return fact;
  }));
}

function notice(target, message, tone = "") {
  target.hidden = !message;
  target.textContent = message;
  target.classList.toggle("is-error", tone === "error");
  target.classList.toggle("is-success", tone === "success");
}

function playEntrance(target, from, durationToken) {
  const styles = getComputedStyle(document.documentElement);
  return target.animate([from, { opacity: 1, transform: "none" }], {
    duration: Number.parseFloat(styles.getPropertyValue(durationToken)),
    easing: styles.getPropertyValue("--enter").trim(),
  });
}

function status(message, tone) {
  const target = byId("admin-status");
  statusMotion?.cancel();
  notice(target, message, tone);
  if (message && !reducedMotion.matches) {
    statusMotion = playEntrance(target, { opacity: 0.45 }, "--motion-toast");
  }
}
reducedMotion.addEventListener("change", event => {
  if (!event.matches) return;
  statusMotion?.cancel();
  routeMotion?.cancel();
});

function activeAdmin() {
  return demoSession?.account.role === "admin" && !demoSession.account.blocked;
}

function markListBusy(busy) {
  byId("accounts-results").setAttribute("aria-busy", String(busy));
  previous.disabled = busy || listPage === 1;
  next.disabled = busy || !hasNextPage();
  const feedback = byId("accounts-status");
  feedback.textContent = busy ? "Loading…" : "";
  feedback.hidden = !busy;
}

function matchedAccounts() {
  const query = filters.elements.q.value.trim().toLowerCase();
  const role = filters.elements.role.value;
  const blocked = filters.elements.blocked.value;
  return accounts.filter(account => account.email.toLowerCase().includes(query)
    && (!role || account.role === role)
    && (!blocked || String(account.blocked) === blocked));
}

function hasNextPage() {
  return matchedAccounts().length > listPage * pageSize;
}

function queueList(reset, delay = 100) {
  clearTimeout(listTimer);
  if (reset) listPage = 1;
  markListBusy(true);
  listTimer = setTimeout(() => {
    if (currentPage === "/admin/users" && activeAdmin()) renderAccounts();
  }, delay);
}

function accountRow(account) {
  const row = element("tr", "account-row");
  row.setAttribute("role", "row");
  const email = element("td", "account-email", account.email);
  const displayRole = element("td", "account-role", roleName(account.role));
  const stateCell = element("td", "account-status");
  const state = element("span", "account-state" + (account.blocked ? " is-blocked" : ""));
  const dot = element("span", "dot");
  dot.setAttribute("aria-hidden", "true");
  state.append(dot, account.blocked ? "Blocked" : "Active");
  stateCell.append(state);
  if (account.temporary) stateCell.append(element("small", "status-detail", "Password change required"));

  const quota = element("td", "quota");
  const friendly = bytes(account.quota);
  const exact = exactBytes(account.quota);
  const quotaLabel = element("span", "mobile-quota-label", "Quota");
  quotaLabel.setAttribute("aria-hidden", "true");
  const quotaValue = element("span", "quota-value", friendly);
  if (exactQuotas && exact !== friendly) quotaValue.append(element("small", "quota-exact", exact));
  quota.append(quotaLabel, quotaValue);
  const actions = element("td", "row-actions");
  const menu = element("details", "row-menu");
  const trigger = element("summary", "button icon-button quiet");
  trigger.dataset.mobileDisclosure = "";
  trigger.setAttribute("aria-label", `Actions for ${account.email}`);
  const icon = element("span");
  icon.dataset.icon = "ellipsis";
  trigger.append(icon);
  installIcons(trigger);
  const group = element("div", "action-group");
  const edit = element("button", "button quiet", "Edit");
  edit.type = "button";
  edit.dataset.inventoryId = `admin.users.edit.${account.id}`;
  edit.addEventListener("click", () => {
    closeMobileDisclosure();
    openEditor(account, mobileHeader.matches ? trigger : edit);
  });
  const security = element("a", "button quiet", "Security");
  security.href = `#/admin/security?account_id=${account.id}`;
  security.dataset.inventoryId = `admin.users.security.${account.id}`;
  group.append(edit, security);
  menu.append(trigger, group);
  setDisclosureOpen(menu, !mobileHeader.matches);
  actions.append(menu);
  row.append(email, displayRole, stateCell, quota, actions);
  for (const cell of row.cells) cell.setAttribute("role", "cell");
  return row;
}

function renderAccounts() {
  if (mobileDisclosure && rows.contains(mobileDisclosure)) closeMobileDisclosure();
  const matched = matchedAccounts();
  listPage = Math.min(listPage, Math.max(1, Math.ceil(matched.length / pageSize)));
  const offset = (listPage - 1) * pageSize;
  const results = matched.slice(offset, offset + pageSize);
  rows.replaceChildren(...results.map(accountRow));
  byId("accounts-count").textContent = matched.length
    ? `${offset + 1}–${offset + results.length} of ${matched.length}` : "0 accounts";
  byId("accounts-empty").hidden = results.length !== 0;
  byId("accounts-results").querySelector(".admin-table-scroll").hidden = results.length === 0;
  byId("accounts-pagination").hidden = listPage === 1 && matched.length <= pageSize;
  const applied = [filters.elements.role, filters.elements.blocked].filter(field => field.value).length;
  const filterCount = byId("active-filter-count");
  filterCount.textContent = `(${applied})`;
  filterCount.hidden = applied === 0;
  pageNumber.textContent = `Page ${listPage}`;
  markListBusy(false);
}

function cancelRefresh() {
  clearTimeout(refreshTimer);
  clearTimeout(listTimer);
  refreshButton.removeAttribute("aria-busy");
}

function goRoute(path, { replace = false, focus = true, state = null } = {}) {
  const hash = "#" + path;
  if (location.hash !== hash) history[replace ? "replaceState" : "pushState"](state, "", hash);
  renderRoute(path, { focus });
}

function renderRoute(hash, { focus = true } = {}) {
  const target = hash === "/" || !hash ? "/admin" : hash;
  const [path, query] = target.split("?");
  const admin = Object.hasOwn(routes, path);
  const entry = ["/login", "/setup", "/settings/2fa"].includes(path) || path.startsWith("/s/");
  const publicView = path.startsWith("/s/");
  if (!demoSession && !publicView && !["/setup", "/login"].includes(path)) {
    goRoute("/login?return=" + encodeURIComponent(target), { replace: true, focus });
    return;
  }
  cancelRefresh();
  if (editor) closeDialog(true);
  closeDrawer(false);
  closeMobileDisclosure();
  prepareWorkspaceRoute(path, target);
  const navigating = target !== currentRoute;
  if (path !== currentPage) listPage = 1;
  currentRoute = target;
  currentPage = path;
  currentQuery = new URLSearchParams(query);
  const canView = !admin || activeAdmin();
  const heading = byId("admin-title");
  const description = byId("admin-description");
  const brand = byId("workspace-brand");
  document.querySelector(".shell").hidden = entry;
  byId("entry-screen").hidden = !entry;
  byId("entry-tools").hidden = publicView;
  byId("entry-brand").dataset.inventoryId = path === "/settings/2fa" ? "settings.brand" : "entry.brand";
  const themeScope = admin ? "admin" : path === "/setup" ? "install" : path === "/login" ? "login"
    : path === "/settings/2fa" ? "settings" : "files";
  inventory(themeToggle, "theme." + themeScope);
  placeThemeForRoute(entry);
  if (navigating) routeMotion?.cancel();

  if (entry) {
    renderAccess(path, currentQuery);
    if (focus) {
      window.scrollTo(0, 0);
      byId("entry-content").querySelector("h1")?.focus({ preventScroll: true });
    }
    if (navigating && focus && !reducedMotion.matches) {
      routeMotion = playEntrance(byId("entry-content"), { opacity: .45, transform: "translateY(6px)" }, "--motion-navigation");
    }
    return;
  }

  adminNav.hidden = !admin || !canView;
  sidebarFooter.hidden = !admin;
  fileNav.hidden = admin;
  fileFooter.hidden = admin;
  byId("admin-link").hidden = !activeAdmin();
  drawerToggle.hidden = !canView;
  inventory(drawerToggle, admin ? "admin.drawer.open" : "files.menu.open");
  inventory(drawerClose, admin ? "admin.drawer.close" : "files.menu.close");
  inventory(drawer, admin ? "admin.drawer" : "files.menu.backdrop");
  drawerToggle.setAttribute("aria-label", admin ? "Open administration menu" : "Open menu");
  drawerClose.setAttribute("aria-label", admin ? "Close administration menu" : "Close menu");
  byId("admin-drawer-title").textContent = admin ? "Administration" : "Workspace";
  byId("shell-label").textContent = admin ? "Administration" : "Workspace";
  brand.dataset.inventoryId = admin ? "admin.brand" : "files.home";
  byId("admin-account").textContent = demoSession?.account.email || "";
  byId("admin-account").closest(".profile").hidden = !canView;
  byId("admin-actions").hidden = !admin || !canView;
  byId("file-actions").hidden = admin;
  byId("breadcrumbs").hidden = admin;
  byId("admin-content").hidden = !canView;
  const selectedSection = admin ? adminSections[path] : "files-page";
  for (const section of byId("admin-content").children) section.hidden = section.id !== selectedSection;
  byId("create-account").hidden = path !== "/admin/users";
  description.hidden = !canView;
  refreshButton.dataset.inventoryId = "admin.refresh." + (path.split("/")[2] || "overview");
  for (const link of adminNav.querySelectorAll("a")) {
    if (link.hash === "#" + path) link.setAttribute("aria-current", "page");
    else link.removeAttribute("aria-current");
  }
  status(canView ? "" : "An administrator account is required. Sign in with an administrator demo account.");
  if (admin) {
    heading.textContent = canView ? routes[path] : "Access denied";
    description.textContent = ({
      "/admin": "Instance health, resource usage and accounts.", "/admin/users": "Manage access and storage quotas.",
      "/admin/storage": "Filesystem capacity and account usage.", "/admin/security": "Two-factor authentication and sessions.",
      "/admin/audit": "Administrative changes and operation history.",
    })[path];
    if (canView) renderAdminView(path, true);
  } else renderWorkspace(path, currentQuery);
  document.title = heading.textContent + " · GoCloudEngine";
  if (focus) {
    window.scrollTo(0, 0);
    const destination = path === "/admin/security" && query !== undefined ? byId("security-account-title") || heading : heading;
    if (!workDialog.open && (admin || !restorePreviewFocus())) destination.focus({ preventScroll: true });
  }
  if (navigating && canView && focus && !reducedMotion.matches) {
    routeMotion = playEntrance(byId(selectedSection), { opacity: .45, transform: "translateY(6px)" }, "--motion-navigation");
  }
}

function renderAdminView(path, fromRoute = false) {
  if (path === "/admin") renderOverview();
  else if (path === "/admin/users") renderAccounts();
  else renderExtraAdmin(path, currentQuery, fromRoute);
}

function refresh() {
  if (refreshButton.hasAttribute("aria-busy")) return;
  refreshButton.setAttribute("aria-busy", "true");
  status("Refreshing…");
  if (currentPage === "/admin/users") {
    clearTimeout(listTimer);
    listPage = 1;
    markListBusy(true);
  }
  refreshTimer = setTimeout(() => {
    if (currentPage === "/admin") {
      sampleIndex = (sampleIndex + 1) % samples.length;
      cumulativeCPU += samples[sampleIndex].cpuDelta;
      poolWaits++;
      poolWaitTime += samples[sampleIndex].waitDelta;
      lastRefresh = new Date();
      renderOverview();
    } else {
      if (currentPage !== "/admin/users") resetAdminPaging(currentPage);
      renderAdminView(currentPage);
    }
    refreshButton.removeAttribute("aria-busy");
    status("Updated.", "success");
  }, 230);
}

const systemTheme = matchMedia("(prefers-color-scheme: dark)");
const themeToggle = byId("theme-toggle");
let themePreference;
let themeApplied = false;
let themeTimer;
try { themePreference = localStorage.getItem("gce.rc4.prototype.theme"); } catch { /* Optional preference. */ }

function setTheme() {
  const dark = themePreference === "dark" || (themePreference !== "light" && systemTheme.matches);
  const root = document.documentElement;
  const theme = dark ? "dark" : "light";
  if (themeApplied && root.dataset.theme !== theme && !reducedMotion.matches) {
    root.classList.add("theme-changing");
    clearTimeout(themeTimer);
    const duration = Number.parseFloat(getComputedStyle(root).getPropertyValue("--motion-theme"));
    themeTimer = setTimeout(() => root.classList.remove("theme-changing"), duration);
  }
  root.dataset.theme = theme;
  themeApplied = true;
  themeToggle.setAttribute("aria-pressed", String(dark));
  themeToggle.title = dark ? "Switch to light theme" : "Switch to dark theme";
}

themeToggle.addEventListener("click", () => {
  themePreference = document.documentElement.dataset.theme === "dark" ? "light" : "dark";
  try { localStorage.setItem("gce.rc4.prototype.theme", themePreference); } catch { /* Optional preference. */ }
  setTheme();
});
systemTheme.addEventListener("change", setTheme);

function syncResponsiveControls() {
  const active = document.activeElement;
  const navFocus = [adminNav, sidebarFooter, fileNav, fileFooter].some(node => node.contains(active));
  const menu = active.closest(".row-menu");
  closeDrawer(false);
  closeMobileDisclosure();
  const mobile = mobileHeader.matches;
  const navParent = mobile ? byId("drawer-navigation") : desktopNav;
  navParent.append(adminNav, fileNav, sidebarFooter, fileFooter);
  placeThemeForRoute(!byId("entry-screen").hidden);
  setDisclosureOpen(facets, !mobile);
  byId("accounts-results").querySelector(".admin-table-scroll").tabIndex = mobile ? -1 : 0;
  for (const disclosure of rows.querySelectorAll(".row-menu")) setDisclosureOpen(disclosure, !mobile);
  for (const disclosure of document.querySelectorAll(".extra-filters .account-facets")) setDisclosureOpen(disclosure, !mobile);
  if (navFocus) (mobile ? drawerToggle : active).focus();
  else if (active === themeToggle || active === drawerClose || active === drawerToggle) themeToggle.focus();
  else if (menu) menu.querySelector(mobile ? "summary" : "button").focus();
  else if (facets.contains(active) && mobile) facets.querySelector("summary").focus();
  else if (active === facets.querySelector("summary")) filters.elements.q.focus();
}
function placeThemeForRoute(entry) {
  const parent = entry ? byId("entry-tools") : document.querySelector(mobileHeader.matches ? ".admin-brand" : ".workspace-tools");
  if (themeToggle.parentElement === parent) return;
  if (!entry && mobileHeader.matches) parent.insertBefore(themeToggle, drawerToggle);
  else parent.append(themeToggle);
}
mobileHeader.addEventListener("change", syncResponsiveControls);

function openEditor(account, trigger) {
  const scope = account ? "edit" : "create";
  const form = byId("editor-template").content.firstElementChild.cloneNode(true);
  const fields = form.elements;
  const draft = { account, scope, trigger, form, busy: false };
  editor = draft;
  form.querySelector("[data-edit]").hidden = !account;
  form.querySelector("[data-create]").hidden = !!account;
  fields.blocked.disabled = !account;
  fields.temporary_password.disabled = !!account;
  fields.temporary_password.required = !account;
  fields.email.value = account?.email ?? "";
  fields.role.value = account?.role ?? "user";
  fields.blocked.value = String(account?.blocked ?? false);
  fields.quota_bytes.value = account?.quota?.toString() ?? "";
  if (account) fields.quota_mode.options[0].textContent = "Keep current · " + bytes(account.quota);
  fields.email.dataset.inventoryId = `admin.editor.email.${scope}`;
  fields.role.dataset.inventoryId = `admin.editor.role.${scope}`;
  fields.blocked.dataset.inventoryId = "admin.editor.status";
  fields.temporary_password.dataset.inventoryId = "admin.editor.password.create";
  fields.quota_mode.dataset.inventoryId = `admin.editor.quota.${scope}`;
  fields.quota_bytes.dataset.inventoryId = `admin.editor.bytes.${scope}`;
  const cancel = form.querySelector("[data-close-editor]");
  cancel.dataset.inventoryId = `admin.editor.cancel.${scope}`;
  form.querySelector("[type=submit]").dataset.inventoryId = `admin.editor.continue.${scope}`;
  fields.quota_mode.addEventListener("change", () => {
    const limited = fields.quota_mode.value === "limited";
    form.querySelector("[data-quota-bytes]").hidden = !limited;
    fields.quota_bytes.disabled = !limited;
    fields.quota_bytes.required = limited;
  });
  cancel.addEventListener("click", () => closeDialog());
  form.addEventListener("submit", event => {
    event.preventDefault();
    continueEditor(draft);
  });
  installIcons(form);
  showEditor(draft);
}

function dialogStep(title, description, body, focus) {
  byId("admin-dialog-title").textContent = title;
  byId("admin-dialog-description").textContent = description;
  dialogBody.replaceChildren(body);
  if (!dialog.open) {
    dialog.inert = false;
    dialog.showModal();
  }
  dialog.scrollTop = 0;
  (focus || byId("admin-dialog-title")).focus({ preventScroll: true });
}

function showEditor(draft) {
  dialogStep(draft.account ? "Edit account" : "Create account",
    draft.account?.email ?? "The user will choose a new password at first sign-in.",
    draft.form, draft.form.elements.email);
}

function continueEditor(draft) {
  const { account, form } = draft;
  const fields = form.elements;
  const error = form.querySelector(".form-alert");
  const email = fields.email.value.trim();
  const role = fields.role.value;
  const blocked = fields.blocked.value === "true";
  let quota = account ? account.quota : instanceDefault;
  if (fields.quota_mode.value === "unlimited") quota = null;
  if (fields.quota_mode.value === "limited") {
    quota = BigInt(fields.quota_bytes.value);
    if (quota > maxQuota) {
      notice(error, "Enter a quota between 0 and 9223372036854775807 bytes.", "error");
      fields.quota_bytes.focus();
      return;
    }
  }
  if (account && email === account.email && role === account.role && blocked === account.blocked && quota === account.quota) {
    notice(error, "Change a field before continuing.", "error");
    fields.email.focus();
    return;
  }
  notice(error, "");
  draft.values = { email, role, blocked, quota };
  showConfirmation(draft);
}

function confirmationDescription(draft) {
  const { account, values } = draft;
  if (draft.special) return account.email + " · " + adminSpecialActions[draft.special];
  const changes = [account?.email ?? values.email];
  if (account && account.email !== values.email) changes.push("Email → " + values.email);
  if (!account || account.role !== values.role) changes.push("Role → " + roleName(values.role));
  if (account && account.blocked !== values.blocked) changes.push(values.blocked ? "Block sign-in" : "Unblock sign-in");
  if (!account || account.quota !== values.quota) changes.push("Quota → " + bytes(values.quota));
  return changes.join(" · ");
}

function showConfirmation(draft) {
  const form = byId("confirmation-template").content.firstElementChild.cloneNode(true);
  const submit = form.querySelector("[type=submit]");
  const action = draft.special || (draft.account ? "update_user" : "create_user");
  const labels = { create_user: "Create account", update_user: "Update account", ...adminSpecialActions };
  form.querySelector("#demo-confirmation-hint").replaceChildren(
    "Demo only. Password ", element("code", "", demoPassword(demoSession.account)), " · code ", element("code", "", "123456"), ".",
  );
  submit.textContent = "Confirm " + labels[action].toLowerCase();
  submit.dataset.inventoryId = "admin.confirm.submit." + action;
  form.querySelector(".admin-setup-link").href = "#/settings/2fa?return=" + encodeURIComponent(currentRoute);
  const goBack = form.querySelector("[data-back-editor]");
  if (!draft.form) {
    goBack.textContent = "Cancel";
    goBack.dataset.inventoryId = "admin.confirm.cancel";
  }
  goBack.addEventListener("click", () => {
    form.reset();
    if (draft.special === "reset_password") openResetForm(draft);
    else if (draft.form) showEditor(draft);
    else closeDialog();
  });
  form.addEventListener("submit", event => {
    event.preventDefault();
    if (!draft.busy) void confirm(draft, form, submit);
  });
  installIcons(form);
  dialogStep("Confirm administrator action", confirmationDescription(draft), form, form.elements.password);
}

function validateWrite(draft) {
  const { account, values } = draft;
  if (accounts.some(other => other !== account && other.email.toLowerCase() === values.email.toLowerCase())) {
    return "An account with this email already exists.";
  }
  const usage = account ? accountStorageUsed(account) + accountReserved(account.id) : 0n;
  if (account && values.quota !== null && values.quota < usage) {
    return "The quota must cover used bytes and active upload reservations.";
  }
  if (account?.role === "admin" && !account.blocked && (values.role !== "admin" || values.blocked)
      && !accounts.some(other => other !== account && other.role === "admin" && !other.blocked)) {
    return "Keep at least one active administrator. Change the role or status before continuing.";
  }
  return "";
}

async function confirm(draft, form, submit) {
  const { password, totp_code: code } = form.elements;
  const back = form.querySelector("[data-back-editor]");
  const setup = form.querySelector(".admin-setup-link");
  const alert = form.querySelector(".form-alert");
  const confirmationCode = code.value;
  const passwordMatches = password.value === demoPassword(demoSession.account);
  draft.busy = dialogClose.disabled = submit.disabled = back.disabled = true;
  password.readOnly = code.readOnly = true;
  notice(alert, "Confirming…");
  await new Promise(resolve => setTimeout(resolve, 270));
  if (editor !== draft) return;
  draft.busy = dialogClose.disabled = submit.disabled = back.disabled = false;
  password.readOnly = code.readOnly = false;
  code.value = "";
  let message = "";
  let field = code;
  if (!passwordMatches) {
    message = "Current password is incorrect. Use the demo password shown above.";
    field = password;
  } else if (confirmationCode === "123457") {
    message = "This code has already been used. Enter a fresh code.";
  } else if (confirmationCode === "123458") {
    message = "The confirmation expired or is no longer valid. Confirm again with a fresh code.";
  } else if (confirmationCode === "123450" || !demoSession?.account.totp) {
    message = "Enable two-factor authentication before confirming this operation.";
    field = setup;
  } else if (!["123456", "123459"].includes(confirmationCode)) {
    message = "Enter a valid code from your authenticator app.";
  }
  if (message) {
    notice(alert, message, "error");
    field.focus();
    return;
  }
  password.value = "";
  message = draft.special ? validateAdminSpecial(draft) : validateWrite(draft);
  if (message) {
    notice(alert, message, "error");
    password.focus();
    return;
  }

  if (confirmationCode === "123459") {
    showUnknown(draft);
    return;
  }
  if (draft.special) {
    applyAdminSpecial(draft);
    return;
  }
  const account = draft.account ?? { id: demoId(nextDemoId++), used: 0n, temporary: true, totp: false, sessions: [] };
  const old = draft.account ? { ...draft.account } : null;
  Object.assign(account, draft.values);
  if (!draft.account) accounts.unshift(account);
  if (account === demoSession.account) byId("admin-account").textContent = account.email;
  recordAudit(draft.account ? "update_user" : "create_user", account, old);

  const messagePrefix = draft.account ? "Updated" : "Created";
  const outcome = `${messagePrefix} ${draft.values.email}.`;
  closeDialog();
  if (!activeAdmin()) {
    renderRoute(currentPage);
    status(outcome + " An administrator account is required. Reload to restore the demo data.");
    return;
  }

  cancelRefresh();
  const adjusted = !draft.account && revealCreatedAccount(account);
  renderAccounts();
  byId("admin-title").focus();
  const detail = adjusted ? " Filters were adjusted to show this account."
    : draft.account && !matchedAccounts().includes(draft.account) ? " This account no longer matches the current filters." : "";
  status(outcome + detail, "success");
  if (!draft.account) rows.rows[0]?.cells[0]?.scrollIntoView({ block: "nearest", inline: "nearest" });
}

function revealCreatedAccount(account) {
  const { q, role, blocked } = filters.elements;
  let adjusted = false;
  for (const [field, matches] of [
    [q, account.email.toLowerCase().includes(q.value.trim().toLowerCase())],
    [role, !role.value || account.role === role.value],
    [blocked, !blocked.value || String(account.blocked) === blocked.value],
  ]) {
    if (matches) continue;
    field.value = "";
    adjusted = true;
  }
  listPage = 1;
  byId("accounts-results").querySelector(".admin-table-scroll").scrollLeft = 0;
  return adjusted;
}

function showUnknown(draft) {
  const operationId = demoId(nextDemoId++);
  const message = "The write outcome is unknown. Check the audit log and account state before trying again.";
  const link = scope => {
    const target = element("a", "button", "Check Audit log");
    target.href = `#/admin/audit?operation_id=${operationId}`;
    target.dataset.operationId = operationId;
    target.dataset.inventoryId = `admin.outcome.audit.${scope}`;
    return target;
  };
  const body = element("div");
  const footer = element("div", "modal-actions");
  footer.append(link("dialog"));
  body.append(element("p", "notice is-error", message), element("code", "outcome-id", operationId), footer);
  draft.form?.reset();
  dialogStep("Check operation outcome", "Operation ID", body);
  status(message, "error");
  byId("admin-status").append(link("status"));
}

function closeDialog(force = false) {
  if (!editor || (editor.busy && !force)) return;
  const { trigger, form } = editor;
  editor = null;
  form?.reset();
  dialogBody.querySelector("form")?.reset();
  dialogClose.disabled = false;
  dialog.close();
  dialog.inert = true;
  (trigger.isConnected && trigger.getClientRects().length ? trigger : byId("admin-title")).focus({ preventScroll: true });
}

function closeDrawer(restoreFocus = true) {
  if (!drawer.open) return;
  drawer.close();
  drawer.inert = true;
  drawerToggle.setAttribute("aria-expanded", "false");
  if (restoreFocus) drawerToggle.focus({ preventScroll: true });
}

function setDisclosureOpen(disclosure, open) {
  disclosure.open = open;
  disclosure.querySelector(".filter-fields, .action-group").inert = !open;
}

function closeMobileDisclosure(restoreFocus = false) {
  if (!mobileDisclosure) return;
  const disclosure = mobileDisclosure;
  mobileDisclosure = null;
  setDisclosureOpen(disclosure, false);
  if (restoreFocus) disclosure.querySelector("summary").focus({ preventScroll: true });
}

drawerToggle.addEventListener("click", () => {
  closeMobileDisclosure();
  drawer.inert = false;
  drawer.showModal();
  drawerToggle.setAttribute("aria-expanded", "true");
  (adminNav.querySelector('[aria-current="page"]') || drawerClose).focus();
});
drawerClose.addEventListener("click", () => closeDrawer());
drawer.addEventListener("cancel", event => {
  event.preventDefault();
  closeDrawer();
});
drawer.addEventListener("click", event => {
  if (event.target === drawer) closeDrawer();
});

dialogClose.addEventListener("click", () => closeDialog());
dialog.addEventListener("cancel", event => {
  event.preventDefault();
  closeDialog();
});
dialog.addEventListener("click", event => {
  if (event.target === dialog) closeDialog();
});
function trapTab(event) {
  if (event.key !== "Tab") return;
  const tabbable = [...event.currentTarget.querySelectorAll("button, a[href], input, select, summary")]
    .filter(node => node.tabIndex >= 0 && !node.disabled && node.getClientRects().length
      && (node.tagName === "SUMMARY" || !node.closest("details:not([open])")));
  const first = tabbable[0];
  const last = tabbable.at(-1);
  if (!first) return;
  if (!tabbable.includes(document.activeElement) || document.activeElement === (event.shiftKey ? first : last)) {
    event.preventDefault();
    (event.shiftKey ? last : first).focus();
  }
}
dialog.addEventListener("keydown", trapTab);
drawer.addEventListener("keydown", trapTab);

document.addEventListener("keydown", event => {
  if (event.key === "Escape" && mobileDisclosure && !dialog.open && !drawer.open) {
    event.preventDefault();
    closeMobileDisclosure(true);
  }
});

document.addEventListener("click", event => {
  const disclosureToggle = event.target.closest("summary[data-mobile-disclosure]");
  if (disclosureToggle && mobileHeader.matches) {
    event.preventDefault();
    const disclosure = disclosureToggle.parentElement;
    const alreadyOpen = mobileDisclosure === disclosure;
    closeMobileDisclosure();
    if (!alreadyOpen) {
      const triggerBounds = disclosureToggle.getBoundingClientRect();
      disclosure.toggleAttribute("data-opens-up", innerHeight - triggerBounds.bottom < 112 && triggerBounds.top > 112);
      setDisclosureOpen(disclosure, true);
      mobileDisclosure = disclosure;
    }
    return;
  }
  if (mobileDisclosure && !mobileDisclosure.contains(event.target)) closeMobileDisclosure();

  const skip = event.target.closest(".skip-link");
  if (skip) {
    event.preventDefault();
    (byId("entry-screen").hidden ? byId("admin-title") : byId("entry-content").querySelector("h1")).focus();
    return;
  }
  const routeLink = event.target.closest('a[href^="#/"]');
  if (routeLink && event.button === 0 && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey) {
    event.preventDefault();
    if (editor?.busy) return;
    const nextRoute = routeLink.hash.slice(1);
    if (nextRoute === currentRoute) closeDrawer();
    else goRoute(nextRoute);
  }
});

filters.addEventListener("submit", event => {
  event.preventDefault();
  queueList(true, 0);
});
filters.addEventListener("input", event => queueList(true, event.target.name === "q" ? 280 : 0));
const movePage = delta => {
  listPage += delta;
  pageNumber.tabIndex = -1;
  pageNumber.focus({ preventScroll: true });
  queueList(false);
};
previous.addEventListener("click", () => movePage(-1));
next.addEventListener("click", () => movePage(1));
byId("exact-quotas").addEventListener("click", event => {
  exactQuotas = !exactQuotas;
  event.currentTarget.setAttribute("aria-pressed", String(exactQuotas));
  clearTimeout(listTimer);
  renderAccounts();
});
byId("create-account").addEventListener("click", event => openEditor(null, event.currentTarget));
refreshButton.addEventListener("click", refresh);
window.addEventListener("hashchange", event => renderRoute(new URL(event.newURL).hash.slice(1)));
