"use strict";

const coverageNotes = [
  ["Prototype only · mobile navigation", "One responsive drawer moves the original navigation and account controls."],
  ["Prototype only · mobile filters", "Users disclosure reveals the original Role and Status fields."],
  ["Prototype only · mobile row actions", "Actions opens the original Edit and Security controls."],
];
const localLimits = [
  "Sessions, accounts, transfers and newly created public links live in this tab until reload. Seeded public links work on a fresh page. The tab keeps theme and grid/list preferences only.",
  "Authentication, TOTP enrollment and reauth use fixed fictional values. QR, rate limits, session expiration, cryptographic verification and cross-tab coordination are outside this prototype.",
  "PDF draws three sample pages. Production PDF.js, range requests, EXIF thumbnails and server download tickets are not reproduced.",
  "Transfers, pagination and cleanup use local timers and arrays. Real resumable bytes, prefix integrity, server cursors, reconnect and journal recovery are outside this prototype.",
  "Bulk operations can stop or report conflicts. Concurrent backend writes and ambiguous per-item server outcomes are outside this prototype.",
  "Audit and diagnostics are local fixtures. There is no live telemetry, database, external recipient or administrative API. A simulated uncertain write does not mutate data.",
];
const walkthroughs = [
  ["Folder retry", "/folders/review"], ["File listing retry", "/folders/archive"], ["Unavailable folder", "/folders/missing-demo"],
  ["Demo login", "/login"], ["Demo setup", "/setup"], ["Public download", "/s/handoff-demo"], ["Expired public link", "/s/expired-demo"],
  ["Catalog retry", "/search?q=notes&from=/files&retry=1"],
  ["Users", "/admin/users"], ["Security", "/admin/security"], ["My files", "/files"], ["Search results", "/search?q=notes&from=/files"],
];

const controlMap = [
  ["theme.{scope}", "#theme-toggle, кнопка Dark theme"],
  ["install.token", "input[name=token], Setup token"],
  ["install.email", "input[name=email], Email"],
  ["install.password", "input[name=password], Password"],
  ["install.quota", "input[name=quota_gib], Storage quota (GiB)"],
  ["install.submit", "form[action=\"/setup\"] [type=submit], Create account"],
  ["login.email", "#email, Email"],
  ["login.password", "#password, Password"],
  ["login.new-password", "#new-password, New password"],
  ["login.code", "#totp, Two-factor code"],
  ["login.submit", "#login-submit"],
  ["login.back", "#login-back, Back to sign in"],
  ["settings.brand", ".entry-header a.brand[href=\"/files\"]"],
  ["settings.back", ".back-link[href=\"/files\"], Back to files"],
  ["settings.password", "#setup-form #password, Password"],
  ["settings.current-code", "#current-totp, Current authenticator code"],
  ["settings.enroll", "#setup-form [type=submit], Start enrollment"],
  ["settings.disable", "#disable-otp, Disable existing 2FA"],
  ["settings.new-code", "#setup-code, 6-digit code"],
  ["settings.verify", "#setup-confirm [type=submit], Verify and enable"],
  ["settings.sign-in", "#setup-sign-in, sign in again"],
  ["public.download", "a[href=\"?download=1\"], Download file"],
  ["files.home", "#files-home, GoCloudEngine home"],
  ["files.menu.open", "#sidebar-toggle, Open menu"],
  ["files.menu.close", "#sidebar-close, Close menu"],
  ["files.menu.backdrop", "#sidebar-backdrop"],
  ["files.nav.files", "[data-catalog-view=files], My files"],
  ["files.nav.shares", "[data-catalog-view=shares], Public links"],
  ["files.nav.trash", "[data-catalog-view=trash], Trash"],
  ["files.nav.admin", "#admin-link, Administration"],
  ["files.account", ".account-link[href=\"/settings/2fa\"]"],
  ["files.sign-out", "#sign-out, Sign out"],
  ["files.search", "#global-search, Search files and folders"],
  ["files.route.retry", "#route-retry, Retry"],
  ["files.route.home", "#route-home, Back to files"],
  ["files.crumb.{id}", "#breadcrumbs button.crumb[data-drop-folder]"],
  ["files.folder.new.sidebar", "#new-folder"],
  ["files.folder.new.directory", "[data-directory-action=new-folder]"],
  ["files.folder.name", "#new-folder-name, Folder name"],
  ["files.folder.create", "#new-folder-form [type=submit], Create"],
  ["files.folder.cancel", "#new-folder-cancel, Cancel"],
  ["files.upload.sidebar", "#upload"],
  ["files.upload.directory", "[data-directory-action=upload]"],
  ["files.upload.picker", "#file-input[type=file][multiple]"],
  ["files.layout", "#view-toggle, List view"],
  ["files.selection.toggle", "#selection-toggle, Select items"],
  ["files.selection.all", "#select-loaded, Select loaded"],
  ["files.selection.move", "#selection-move, Move"],
  ["files.selection.delete", "#selection-delete, Move to Trash"],
  ["files.folder.retry", "#folder-retry, Retry folders"],
  ["files.file.retry", "#file-retry, Retry files"],
  ["files.folder.more", "#folder-more"],
  ["files.file.more", "#file-more"],
  ["files.card.open.{kind}.{id}", ".file-card[data-id] .card-open"],
  ["files.card.menu.{kind}.{id}", ".file-card-actions[data-action=menu]"],
  ["files.menu.download", "[data-menu-action=download], Download"],
  ["files.menu.share", "[data-menu-action=share], Share"],
  ["files.menu.rename", "[data-menu-action=rename], Rename"],
  ["files.menu.move", "[data-menu-action=move], Move"],
  ["files.menu.delete", "[data-menu-action=delete], Delete"],
  ["files.shortcut.delete", "Delete внутри #file-browser"],
  ["files.shortcut.clear-selection", "Escape внутри #file-browser"],
  ["files.drag.move.{kind}.{id}", ".file-card[draggable=true][data-move-kind][data-id] → [data-drop-folder]"],
  ["files.drag.upload", "#drop-zone → свободная область, папка или крошка"],
  ["catalog.more.{scope}", "#catalog-more, Show more / Retry"],
  ["search.open.{kind}.{id}", "button.catalog-row-name[data-object-path]"],
  ["search.parent.{kind}.{id}", "button[aria-label^=\"Open containing folder for \"]"],
  ["shares.revoke.{id}", "button[aria-label^=\"Revoke link for \"], Revoke"],
  ["trash.select.{kind}.{id}", ".catalog-check input[type=checkbox]"],
  ["trash.select-loaded", "#trash-select-all"],
  ["trash.delete-selected", "#trash-delete-selected"],
  ["trash.empty", "#trash-empty, Empty trash"],
  ["trash.restore.{kind}.{id}", "button[aria-label^=\"Restore \"]"],
  ["trash.purge.{kind}.{id}", "button[aria-label^=\"Delete permanently: \"]"],
  ["item.rename.name", "#rename-name"],
  ["item.share.duration", "#share-duration, Link expires after"],
  ["item.restore.destination", "#restore-location, Choose destination"],
  ["item.destination.up", "#move-up, Parent folder"],
  ["item.destination.folder.{id}", "#move-list .move-folder"],
  ["item.destination.more", "#move-more"],
  ["item.cancel.{scope}", "#item-cancel"],
  ["item.submit.{scope}", "#item-submit"],
  ["trash.dialog.cancel", "#trash-cancel, Cancel"],
  ["trash.dialog.confirm", "#trash-confirm, Delete permanently"],
  ["share.result.link", "#share-link, Public link"],
  ["share.result.copy", "#share-copy, Copy link"],
  ["share.result.close", "#share-close, Close share dialog"],
  ["share.result.done", "#share-done, Done"],
  ["preview.close", "#preview-close, Close preview"],
  ["preview.download", "#preview-download, Download file"],
  ["preview.pdf.download", "#pdf-download, Download PDF"],
  ["preview.pdf.prev", "#pdf-prev, Previous page"],
  ["preview.pdf.next", "#pdf-next, Next page"],
  ["preview.pdf.zoom-out", "#pdf-zoom-out, Zoom out"],
  ["preview.pdf.zoom-in", "#pdf-zoom-in, Zoom in"],
  ["preview.pdf.scroll", "#pdf-scroll"],
  ["transfer.toggle", "#upload-toggle"],
  ["transfer.dismiss", "#upload-dismiss, Dismiss"],
  ["transfer.pause.{id}", ".transfer-row [data-action=pause]"],
  ["transfer.resume.{id}", ".transfer-row [data-action=resume]"],
  ["transfer.cancel.{id}", ".transfer-row [data-action=cancel]"],
  ["transfer.picker.{id}", ".transfer-row input[type=file][hidden]"],
  ["admin.brand", ".admin-brand a.brand, GoCloudEngine files"],
  ["admin.back", ".admin-sidebar-footer a.sidebar-link, Back to files"],
  ["admin.nav.overview", "#admin-nav a[href=\"/admin\"], Overview"],
  ["admin.nav.users", "#admin-nav a[href=\"/admin/users\"], Users"],
  ["admin.nav.storage", "#admin-nav a[href=\"/admin/storage\"], Storage"],
  ["admin.nav.security", "#admin-nav a[href=\"/admin/security\"], Security"],
  ["admin.nav.audit", "#admin-nav a[href=\"/admin/audit\"], Audit log"],
  ["admin.refresh.{scope}", "#admin-actions → Refresh"],
  ["admin.filter.email.{scope}", ".admin-filters input[name=q], Search by email"],
  ["admin.filter.role.{scope}", ".admin-filters select[name=role], Role"],
  ["admin.filter.status.{scope}", ".admin-filters select[name=blocked], Status"],
  ["admin.page.prev.{scope}", ".admin-page-control → Previous"],
  ["admin.page.next.{scope}", ".admin-page-control → Next"],
  ["admin.users.create", "#admin-actions → Create account"],
  ["admin.users.edit.{id}", "Accounts row → Edit"],
  ["admin.users.security.{id}", "Accounts row → a[href^=\"/admin/security?account_id=\"], Security"],
  ["admin.security.find", "Find account"],
  ["admin.security.own", "My account"],
  ["admin.security.setup", "Set up my 2FA"],
  ["admin.security.manage.{id}", "Matching accounts row → Manage"],
  ["admin.security.reset.{id}", "Reset password"],
  ["admin.security.revoke-all.{id}", "Revoke all sessions"],
  ["admin.security.revoke.{family-id}", "Active sessions row → Revoke"],
  ["admin.audit.operation-id", "input[name=operation_id], Operation ID"],
  ["admin.audit.account-id", "input[name=account_id], Account ID"],
  ["admin.audit.action", "select[name=action], Action"],
  ["admin.audit.from", "input[type=datetime-local][name=from], From (local time)"],
  ["admin.audit.to", "input[type=datetime-local][name=to], To (local time, exclusive)"],
  ["admin.table.scroll.{scope}", ".admin-table-scroll[role=region][tabindex=\"0\"]"],
  ["admin.dialog.close", "#admin-dialog-close, Close dialog"],
  ["admin.editor.email.{scope}", "#admin-dialog input[name=email], Email"],
  ["admin.editor.role.{scope}", "#admin-dialog select[name=role], Role"],
  ["admin.editor.status", "#admin-dialog select[name=blocked], Status"],
  ["admin.editor.password.{scope}", "#admin-dialog input[name=temporary_password], Temporary password"],
  ["admin.editor.quota.{scope}", "#admin-dialog select[name=quota_mode], Storage quota"],
  ["admin.editor.bytes.{scope}", "#admin-dialog input[name=quota_bytes], Quota in bytes"],
  ["admin.editor.cancel.{scope}", "#admin-dialog .modal-actions → Cancel"],
  ["admin.editor.continue.{scope}", "#admin-dialog .modal-actions → Continue"],
  ["admin.confirm.password", "#admin-dialog input[name=password], Current password"],
  ["admin.confirm.code", "#admin-dialog input[name=totp_code], Six-digit authenticator code"],
  ["admin.confirm.setup", "#admin-dialog a.admin-setup-link, Set up two-factor authentication"],
  ["admin.confirm.back", "#admin-dialog .modal-actions → Back"],
  ["admin.confirm.cancel", "#admin-dialog .modal-actions → Cancel"],
  ["admin.confirm.submit.{action}", "#admin-dialog .modal-actions [type=submit], Confirm {action label}"],
  ["admin.outcome.audit.{scope}", "Check Audit log"],
];

const table = byId("inventory-rows");
for (const [id, control] of [...controlMap, ...coverageNotes]) {
  const row = element("tr");
  const key = element("td");
  const hook = element("td");
  key.append(element("code", "", id));
  if (id.startsWith("Prototype only")) hook.textContent = "Additional prototype control";
  else {
    const attribute = id.startsWith("files.drag.") ? "data-drag-inventory-id"
      : id.startsWith("files.shortcut.") ? "data-shortcut-inventory-ids" : "data-inventory-id";
    hook.append(element("code", "", attribute));
  }
  row.append(key, hook, element("td", "", control));
  table.append(row);
}

const review = element("div", "coverage-review");
const limitations = element("ul");
limitations.append(...localLimits.map(message => element("li", "", message)));
const links = element("div", "inline-actions");
links.append(...walkthroughs.map(([label, path]) => demoLink(label, path, null, "button quiet")));
links.append(demoButton("Demo transfers", null, addTransferFixtures, "button quiet"));
review.append(element("p", "", "147 inventory ID families · local simulation"), limitations, links);
document.querySelector(".inventory summary").after(review);

installIcons(document);
setTheme();
syncResponsiveControls();
renderRoute(location.hash.slice(1), { focus: false });
