"use strict";

const adminSpecialActions = {
  reset_password: "Reset password", revoke_sessions: "Revoke all sessions", revoke_session: "Revoke session",
};
const auditLabels = {
  create_user: "Create account", update_user: "Update account", ...adminSpecialActions,
  bootstrap_admin: "Bootstrap administrator", promote_admin: "Promote administrator", recover_admin_totp: "Recover administrator TOTP",
};
const demoEpoch = Date.now();
const isoTime = value => new Date(value).toISOString();
const dated = offset => isoTime(demoEpoch + offset);
const createFamily = (mfa, offset = 0) => ({
  id: demoId(nextDemoId++), issued: dated(-offset), refresh: dated(3 * 86400000),
  expiry: dated(28 * 86400000), mfa,
});

for (const [index, account] of accounts.entries()) {
  account.totp = index % 4 === 0;
  account.sessions = account.blocked || account.temporary ? [] : Array.from(
    { length: index === 0 ? 21 : index % 3 + 1 },
    (_, session) => createFamily(account.totp, session * 9300000),
  );
}
demoSession = { account: demoProfile, family: demoProfile.sessions[0].id };

const auditEvents = Array.from({ length: 28 }, (_, index) => {
  const account = accounts[index % accounts.length];
  const action = ["create_user", "update_user", "revoke_session", "reset_password", "promote_admin", "recover_admin_totp", "bootstrap_admin"][index % 7];
  return {
    id: demoId(nextDemoId++), action, time: dated(-(index + 1) * 11400000),
    actor: demoProfile.id, target: account.id, source: index % 7 === 6 ? "Setup" : index % 7 >= 4 ? "CLI" : "Web",
    changes: action === "update_user" ? [["Quota", 10n * GiB, account.quota]] : [["Email", undefined, account.email]],
  };
});

function recordAudit(action, account, before, family) {
  const changes = [];
  if (["create_user", "update_user"].includes(action)) {
    for (const [key, label] of [["email","Email"],["role","Role"],["blocked","Status"],["quota","Quota"]]) {
      if (!before || before[key] !== account[key]) changes.push([label, before?.[key], account[key]]);
    }
  }
  auditEvents.unshift({
    id: demoId(nextDemoId++), action, time: new Date().toISOString(),
    actor: demoSession?.account.id, target: account.id, family, source: "Prototype", changes,
  });
}

const adminPagerStates = new Map();

function pagerState(scope) {
  if (!adminPagerStates.has(scope)) adminPagerStates.set(scope, { page: 1, values: {} });
  return adminPagerStates.get(scope);
}

function resetAdminPaging(path) {
  const scopes = path === "/admin/storage" ? ["storage"] : path === "/admin/audit" ? ["audit"] : ["account-picker", "sessions"];
  for (const scope of scopes) pagerState(scope).page = 1;
}

function extraTable(title, scope, columns, entries, empty) {
  if (!entries.length) return element("p", "admin-empty", empty);
  const region = inventory(element("div", "admin-table-scroll"), "admin.table.scroll." + scope);
  region.tabIndex = mobileHeader.matches ? -1 : 0;
  region.setAttribute("role", "region");
  region.setAttribute("aria-label", title);
  const table = element("table", "admin-table extra-table");
  table.setAttribute("role", "table");
  const head = table.createTHead();
  const header = head.insertRow();
  head.setAttribute("role", "rowgroup");
  header.setAttribute("role", "row");
  for (const label of columns) {
    const th = element("th", "", label);
    th.scope = "col";
    th.setAttribute("role", "columnheader");
    header.append(th);
  }
  const body = table.createTBody();
  body.setAttribute("role", "rowgroup");
  for (const values of entries) {
    const row = body.insertRow();
    row.setAttribute("role", "row");
    for (const [index, value] of values.entries()) {
      const cell = row.insertCell();
      cell.setAttribute("role", "cell");
      const label = element("span", "mobile-cell-label", columns[index]);
      label.setAttribute("aria-hidden", "true");
      const content = element("span", "cell-value");
      content.append(value);
      cell.append(label, content);
    }
  }
  region.append(table);
  return region;
}

function extraPager({ title, scope, tableScope = scope, fields = [], columns, collect, empty }) {
  const root = element("section", "extra-list");
  const state = pagerState(scope);
  const panel = element("div", "solid-panel");
  const heading = element("header", "accounts-header");
  const count = element("span", "muted");
  heading.append(element("h2", "", title), count);
  const feedback = element("p", "table-status");
  feedback.setAttribute("role", "status");
  const result = element("div", "admin-results");
  const pagination = element("div", "admin-page-control");
  const number = element("span", "muted");
  number.tabIndex = -1;
  const previous = demoButton("Previous", "admin.page.prev." + scope, () => turn(-1));
  const next = demoButton("Next", "admin.page.next." + scope, () => turn(1));
  pagination.append(previous, number, next);
  panel.append(heading, feedback, result, pagination);
  let timer;

  function turn(delta) {
    state.page += delta;
    draw();
    number.focus({ preventScroll: true });
  }
  function draw() {
    result.setAttribute("aria-busy", "false");
    let values;
    try {
      values = collect(state.values);
      feedback.hidden = true;
    } catch (error) {
      feedback.textContent = error.message;
      feedback.hidden = false;
      result.replaceChildren();
      count.textContent = "";
      pagination.hidden = true;
      return;
    }
    state.page = Math.min(state.page, Math.max(1, Math.ceil(values.length / pageSize)));
    const offset = (state.page - 1) * pageSize;
    result.replaceChildren(extraTable(title, tableScope, columns, values.slice(offset, offset + pageSize), empty));
    count.textContent = values.length ? `${offset + 1}–${Math.min(values.length, offset + pageSize)} of ${values.length}` : "";
    number.textContent = "Page " + state.page;
    previous.disabled = !offset;
    next.disabled = offset + pageSize >= values.length;
    pagination.hidden = previous.disabled && next.disabled;
  }

  if (fields.length) {
    const form = element("form", "extra-filters");
    form.method = "dialog";
    form.addEventListener("submit", event => event.preventDefault());
    const [mainField, ...extraFields] = fields;
    for (const field of fields) {
      field.control.value = state.values[field.control.name] || "";
    }
    const disclosure = element("details", "account-facets");
    const toggle = element("summary", "button", "Filters");
    toggle.dataset.mobileDisclosure = "";
    const facets = element("div", "filter-fields");
    facets.append(...extraFields.map(field => field.wrapper));
    disclosure.append(toggle, facets);
    setDisclosureOpen(disclosure, !mobileHeader.matches);
    form.append(mainField.wrapper, disclosure);
    form.addEventListener("input", event => {
      state.values[event.target.name] = event.target.value;
      state.page = 1;
      clearTimeout(timer);
      feedback.textContent = "Loading…";
      feedback.hidden = false;
      result.setAttribute("aria-busy", "true");
      previous.disabled = next.disabled = true;
      timer = setTimeout(() => { if (root.isConnected) draw(); }, event.target.type === "search" ? 280 : 100);
    });
    root.append(form);
  }
  root.append(panel);
  draw();
  return root;
}

function findAccounts(values) {
  const query = (values.q || "").trim().toLowerCase();
  return accounts.filter(account => account.email.toLowerCase().includes(query)
    && (!values.role || account.role === values.role) && (!values.blocked || String(account.blocked) === values.blocked));
}

function accountFilters(scope) {
  return [
    demoField("Search by email", "admin.filter.email." + scope, { type: "search", name: "q", maxLength: 254, placeholder: "Email address" }),
    demoField("Role", "admin.filter.role." + scope, { name: "role" }, [["","All roles"],["admin","Administrators"],["user","Users"]]),
    demoField("Status", "admin.filter.status." + scope, { name: "blocked" }, [["","All statuses"],["false","Active"],["true","Blocked"]]),
  ];
}

function overviewStrip(groups) {
  const strip = element("div", "summary glass");
  for (const [label, metrics] of groups) {
    const group = element("section", "summary-group");
    group.append(element("h2", "", label), demoFacts(metrics, "compact-facts"));
    strip.append(group);
  }
  return strip;
}

function renderStorage() {
  const usage = fileUsage();
  const transferSummary = transferStats();
  const top = overviewStrip([
    ["Filesystem", [["Free space", byteValue(62n * GiB - usage)], ["Available inodes", "4,207,831"], ["Total capacity", "Unknown"]]],
    ["Upload reservations", [["Active transfers", String(transferSummary.active)], ["Reserved", byteValue(transferSummary.reserved)]]],
    ["Workspace storage", [["Used", byteValue(usage)], ["Deleted items", byteValue(trashUsage())]]],
  ]);
  const listing = extraPager({
    title: "Account usage", scope: "storage", tableScope: "usage", fields: accountFilters("storage"),
    columns: ["Email", "Quota", "Used", "Reserved"], empty: "No matching accounts.",
    collect: values => findAccounts(values).map(account => [
      account.email, byteValue(account.quota), byteValue(accountStorageUsed(account)), byteValue(accountReserved(account.id)),
    ]),
  });
  const reconciler = element("section", "solid-panel fact-panel");
  reconciler.append(element("h2", "", "Upload reconciler"), demoFacts([
    ["Last sample", demoDate(lastRefresh)], ["Journal size", byteValue(64n * 1024n)],
    ["Journal rows", String(transferSummary.entries)], ["Pending", String(transferSummary.active)],
    ["Committed", String(transferSummary.done)], ["Aborted", String(transferSummary.stopped)],
    ["Quota reservations", byteValue(transferSummary.reserved)], ["Disk reservations", byteValue(transferSummary.reserved)],
    ["Pending due", "0"], ["Cleanup due", "0"], ["Overdue", "0"], ["Pending lag", "0 s"], ["Cleanup lag", "0 s"],
  ]));
  byId("storage-page").replaceChildren(top, listing, reconciler);
}

let securityPickerOpen = false;
let sessionAccountId;
function renderSecurity(params) {
  const selected = accounts.find(account => account.id === params.get("account_id"));
  if (selected?.id !== sessionAccountId) pagerState("sessions").page = 1;
  sessionAccountId = selected?.id;
  const count = accounts.filter(account => account.totp).length;
  const sessions = accounts.flatMap(account => account.sessions);
  const panel = overviewStrip([
    ["Two-factor authentication", [["Enabled accounts", String(count)], ["Disabled accounts", String(accounts.length - count)],
      ["Active admins without TOTP", String(accounts.filter(a => a.role === "admin" && !a.blocked && !a.totp).length)]]],
    ["Session health", [["Active sessions", String(sessions.length)], ["Sessions with MFA", String(sessions.filter(s => s.mfa).length)],
      ["Pending password changes", String(accounts.filter(a => a.temporary).length)]]],
  ]);
  panel.classList.add("two-groups");
  const tools = element("section", "solid-panel fact-panel");
  const buttons = element("div", "inline-actions");
  const picker = extraPager({
    title: "Matching accounts", scope: "account-picker", tableScope: "matching-accounts", fields: accountFilters("account-picker"),
    columns: ["Email", "Role", "Actions"], empty: "No matching accounts.",
    collect: values => findAccounts(values).map(account => [
      account.email, roleName(account.role), accountSecurityLink(account, "Manage", "admin.security.manage." + account.id),
    ]),
  });
  picker.id = "security-picker";
  picker.hidden = !securityPickerOpen;
  const find = demoButton("Find account", "admin.security.find", () => {
    securityPickerOpen = !securityPickerOpen;
    picker.hidden = !securityPickerOpen;
    find.setAttribute("aria-expanded", String(securityPickerOpen));
    if (securityPickerOpen) picker.querySelector("input").focus();
  });
  find.setAttribute("aria-controls", picker.id);
  find.setAttribute("aria-expanded", String(securityPickerOpen));
  buttons.append(find, accountSecurityLink(demoSession.account, "My account", "admin.security.own"),
    demoLink("Set up my 2FA", "/settings/2fa?return=/admin/security", "admin.security.setup", "button quiet"));
  tools.append(element("h2", "", "Manage account security"), buttons, picker);

  const nodes = [panel, tools];
  if (selected) {
    const subject = element("section", "solid-panel fact-panel");
    const title = element("h2", "", selected.email);
    title.id = "security-account-title";
    title.tabIndex = -1;
    const actions = element("div", "inline-actions");
    actions.append(
      demoButton("Reset password", "admin.security.reset." + selected.id, event => startAdminSpecial(selected, "reset_password", event.currentTarget)),
      demoButton("Revoke all sessions", "admin.security.revoke-all." + selected.id, event => startAdminSpecial(selected, "revoke_sessions", event.currentTarget)),
    );
    actions.lastElementChild.disabled = !selected.sessions.length;
    subject.append(title, element("p", "muted", selected.totp ? "TOTP enabled" : "TOTP disabled"), actions);
    const listing = extraPager({
      title: "Active sessions", scope: "sessions", columns: ["Session", "Last issued", "Refresh expires", "Session expires", "Actions"],
      empty: "No active sessions.",
      collect: () => selected.sessions.map(family => [
        element("code", "", family.id), demoDate(family.issued), demoDate(family.refresh), demoDate(family.expiry),
        demoButton("Revoke", "admin.security.revoke." + family.id, event => startAdminSpecial(selected, "revoke_session", event.currentTarget, family.id)),
      ]),
    });
    nodes.push(subject, listing);
  } else if (params.has("account_id")) nodes.push(element("p", "notice is-error", "Account not found."));
  byId("security-page").replaceChildren(...nodes);
}

function accountSecurityLink(account, label, id) {
  return demoLink(label, "/admin/security?account_id=" + account.id, id, "button");
}

const isDemoUuid = value => /^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i.test(value);
function renderAudit(params, fromRoute) {
  const state = pagerState("audit");
  if (fromRoute && (params.has("operation_id") || params.has("account_id"))) {
    state.values = Object.fromEntries(params);
    state.page = 1;
  }
  const fields = [
    demoField("Operation ID", "admin.audit.operation-id", { name: "operation_id", type: "search", maxLength: 36 }),
    demoField("Account ID", "admin.audit.account-id", { name: "account_id", type: "search", maxLength: 36 }),
    demoField("Action", "admin.audit.action", { name: "action" }, [["", "All actions"], ...Object.entries(auditLabels)]),
    demoField("From (local time)", "admin.audit.from", { name: "from", type: "datetime-local" }),
    demoField("To (local time, exclusive)", "admin.audit.to", { name: "to", type: "datetime-local" }),
  ];
  const listing = extraPager({
    title: "Events", scope: "audit", tableScope: "events", fields,
    columns: ["Action", "Time", "Account IDs", "Changes", "Operation ID"], empty: "No matching events.",
    collect: values => {
      const operation = values.operation_id?.trim();
      const account = values.account_id?.trim();
      if ([operation, account].some(value => value && !isDemoUuid(value))) throw new Error("Enter a valid UUID.");
      const from = values.from ? new Date(values.from).getTime() : -Infinity;
      const to = values.to ? new Date(values.to).getTime() : Infinity;
      if (!(from < to)) throw new Error("From must be earlier than To.");
      return auditEvents.filter(event => (!operation || event.id === operation.toLowerCase())
        && (!account || [event.actor, event.target].includes(account.toLowerCase()))
        && (!values.action || event.action === values.action)
        && Date.parse(event.time) >= from && Date.parse(event.time) < to).map(event => {
        const action = element("span", "", auditLabels[event.action]);
        action.append(element("small", "status-detail", event.source));
        const actors = element("span", "stack-values");
        for (const [label, id] of [["Actor", event.actor], ["Target", event.target], ["Session", event.family]]) {
          if (id) actors.append(element("code", "", label + " " + id));
        }
        const changes = element("span", "stack-values");
        for (const [label, before, after] of event.changes) {
          const human = val => label === "Quota" ? exactBytes(val) : label === "Status" ? (val ? "Blocked" : "Active") : String(val);
          changes.append(element("span", "", label + " · " + (before === undefined ? "" : human(before) + " → ") + human(after)));
        }
        return [action, demoDate(event.time), actors, event.changes.length ? changes : "—", element("code", "", event.id)];
      });
    },
  });
  byId("audit-page").replaceChildren(listing);
}

function renderExtraAdmin(path, params, fromRoute) {
  if (path === "/admin/storage") renderStorage();
  if (path === "/admin/security") renderSecurity(params);
  if (path === "/admin/audit") renderAudit(params, fromRoute);
}

function startAdminSpecial(account, special, trigger, family) {
  const draft = { account, special, trigger, family, busy: false };
  editor = draft;
  if (special === "reset_password") openResetForm(draft);
  else showConfirmation(draft);
}

function openResetForm(draft) {
  if (!draft.form) {
    const form = element("form", "admin-dialog-form");
    form.method = "dialog";
    const field = demoField("Temporary password", "admin.editor.password.reset",
      { type: "password", name: "temporary_password", minLength: 8, maxLength: 1024, required: true, autocomplete: "new-password" });
    const cancel = demoButton("Cancel", "admin.editor.cancel.reset", () => closeDialog());
    const proceed = inventory(element("button", "button primary", "Continue"), "admin.editor.continue.reset");
    proceed.type = "submit";
    form.append(field.wrapper, element("p", "muted", "Use a fictional value. The next demo sign-in uses local-demo."), modalButtons(cancel, proceed));
    form.addEventListener("submit", event => { event.preventDefault(); showConfirmation(draft); });
    draft.form = form;
  }
  dialogStep("Reset password", draft.account.email, draft.form, draft.form.elements.temporary_password);
}

function validateAdminSpecial(draft) {
  if (draft.special === "revoke_session" && !draft.account.sessions.some(family => family.id === draft.family)) return "This session is already revoked.";
  if (draft.special === "revoke_sessions" && !draft.account.sessions.length) return "There are no active sessions to revoke.";
  return "";
}

function applyAdminSpecial(draft) {
  const { account, special, family } = draft;
  const ownSession = account === demoSession.account && (special !== "revoke_session" || family === demoSession.family);
  if (special === "reset_password") {
    account.temporary = true;
    delete account.changedPassword;
  }
  account.sessions = special === "revoke_session" ? account.sessions.filter(item => item.id !== family) : [];
  recordAudit(special, account, null, family);
  closeDialog();
  if (ownSession) {
    finishDemoSignOut(currentRoute, "This demo session was revoked. Sign in again.");
    return;
  }
  renderSecurity(currentQuery);
  status(special === "reset_password" ? "Password reset. Existing sessions were revoked." : "Session access revoked.", "success");
  byId("admin-title").focus();
}
