"use strict";

const referenceAsset = new URL("dashboard-reference.jpg", document.currentScript.src).href;
const imageSource = file => file.url || (file === referenceFile ? referenceAsset : "");
const samplePDF = [
  ["Release review", "GoCloudEngine", "Review instance health and resource usage.", "Confirm account changes and storage limits."],
  ["Acceptance checklist", "RC4 demonstration", "Verify keyboard navigation and device layouts.", "Confirm previews and local downloads."],
  ["Operational notes", "Graphite workspace", "Review sessions after administrative changes.", "Release temporary storage after cleanup."],
];

function demoPdfBlob() {
  const objects = [
    "<< /Type /Catalog /Pages 2 0 R >>",
    "<< /Type /Pages /Count 3 /Kids [4 0 R 6 0 R 8 0 R] >>",
    "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
  ];
  for (const [index, lines] of samplePDF.entries()) {
    const stream = "BT /F1 23 Tf 60 730 Td (" + lines[0] + ") Tj /F1 13 Tf " +
      lines.slice(1).map(line => "0 -30 Td (" + line + ") Tj").join(" ") + " ET";
    objects.push(`<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 3 0 R >> >> /Contents ${5 + index * 2} 0 R >>`,
      `<< /Length ${stream.length} >>\nstream\n${stream}\nendstream`);
  }
  let pdf = "%PDF-1.4\n";
  const offsets = [];
  for (const [index, object] of objects.entries()) {
    offsets.push(pdf.length);
    pdf += `${index + 1} 0 obj\n${object}\nendobj\n`;
  }
  const start = pdf.length;
  pdf += `xref\n0 ${objects.length + 1}\n0000000000 65535 f \n` +
    offsets.map(value => String(value).padStart(10, "0") + " 00000 n \n").join("") +
    `trailer\n<< /Size ${objects.length + 1} /Root 1 0 R >>\nstartxref\n${start}\n%%EOF\n`;
  return new Blob([pdf], { type: "application/pdf" });
}

function downloadDemoFile(file) {
  const existing = file.url || imageSource(file);
  const url = existing || URL.createObjectURL(file.format === "pdf" ? demoPdfBlob()
    : new Blob([file.name + "\nGoCloudEngine RC4 demo fixture\n"], { type: "text/plain" }));
  const download = element("a");
  download.href = url;
  download.download = file.name;
  document.body.append(download);
  download.click();
  download.remove();
  if (!existing) setTimeout(() => URL.revokeObjectURL(url), 3000);
}

function openFilePreview(file, returnTo) {
  const body = element("div", "preview-body");
  const controls = element("div", "inline-actions");
  const pdf = file.format === "pdf";
  const image = file.format === "image";
  const download = decorateIcon(demoButton(pdf ? "Download PDF" : "Download file",
    pdf ? "preview.pdf.download" : "preview.download", () => downloadDemoFile(file),
    "button", pdf ? "pdf-download" : "preview-download"), "download");
  const dismiss = () => {
    const origin = history.state?.returnTo;
    hideWorkDialog(false);
    if (origin && origin !== currentRoute) history.back();
    else goRoute(returnTo, { replace: true });
  };
  controls.append(download);
  body.append(controls);
  if (pdf) {
    let page = 1;
    let zoom = 100;
    const tools = element("div", "pdf-tools inline-actions");
    const viewport = inventory(element("div", "pdf-scroll"), "preview.pdf.scroll");
    viewport.id = "pdf-scroll";
    viewport.tabIndex = 0;
    viewport.setAttribute("role", "region");
    viewport.setAttribute("aria-label", "PDF page scroll area");
    const canvas = element("canvas");
    viewport.append(canvas);
    const pageInfo = element("span", "muted");
    pageInfo.id = "pdf-page-info";
    pageInfo.setAttribute("aria-live", "polite");
    const zoomInfo = element("span", "muted");
    zoomInfo.id = "pdf-zoom-info";
    zoomInfo.setAttribute("aria-live", "polite");
    const prev = iconControl("Previous page", "chevron-left", "preview.pdf.prev", () => { page--; paint(); }, "pdf-prev");
    const next = iconControl("Next page", "chevron-right", "preview.pdf.next", () => { page++; paint(); }, "pdf-next");
    const shrink = iconControl("Zoom out", "zoom-out", "preview.pdf.zoom-out", () => { zoom = Math.max(25, Math.round(zoom / 1.2)); paint(); }, "pdf-zoom-out");
    const grow = iconControl("Zoom in", "zoom-in", "preview.pdf.zoom-in", () => { zoom = Math.min(400, Math.round(zoom * 1.2)); paint(); }, "pdf-zoom-in");
    tools.append(prev, pageInfo, next, shrink, zoomInfo, grow);
    body.append(tools, viewport);

    function paint() {
      const width = Math.min(550, Math.max(242, viewport.clientWidth - 8));
      const height = width * 1.27;
      canvas.width = Math.round(width * zoom / 100);
      canvas.height = Math.round(height * zoom / 100);
      const context = canvas.getContext("2d");
      context.scale(canvas.width / 550, canvas.height / 698);
      context.fillStyle = "#f8f8fc";
      context.fillRect(0, 0, 550, 698);
      context.fillStyle = "#4a43b0";
      context.fillRect(42, 52, 48, 4);
      context.fillStyle = "#1d2030";
      context.font = "600 29px Inter, sans-serif";
      context.fillText(samplePDF[page - 1][0], 42, 105);
      context.font = "15px Inter, sans-serif";
      samplePDF[page - 1].slice(1).forEach((line, index) => context.fillText(line, 42, 155 + 29 * index));
      context.font = "13px Inter, sans-serif";
      context.fillText("GoCloudEngine · Demo          " + page, 42, 651);
      pageInfo.textContent = "Page " + page + " of " + samplePDF.length;
      zoomInfo.textContent = zoom + "%";
      prev.disabled = page === 1;
      next.disabled = page === samplePDF.length;
      shrink.disabled = zoom === 25;
      grow.disabled = zoom === 400;
      canvas.setAttribute("aria-label", samplePDF[page - 1].join(". "));
    }
    showWorkDialog("PDF preview", file.name, body, {
      closeId: "preview-close", closeLabel: "Close preview", closeInventory: "preview.close", dismiss, wide: true,
    });
    paint();
    return;
  }
  if (image && imageSource(file)) {
    const stage = element("div", "image-stage");
    const loading = element("p", "muted", "Loading preview…");
    loading.setAttribute("role", "status");
    const img = element("img");
    img.alt = file.name;
    img.hidden = true;
    img.addEventListener("load", () => { loading.hidden = true; img.hidden = false; }, { once: true });
    img.addEventListener("error", () => { loading.textContent = "Preview unavailable. Download the file to inspect it."; }, { once: true });
    stage.append(loading, img);
    body.append(stage);
    img.src = imageSource(file);
  } else {
    body.append(demoFacts([
      ["Name", file.name], ["Type", file.mime || "Text document"], ["Size", byteValue(file.size)],
      ["Location", displayPath(file.parent)], ["Created", demoDate(file.created)],
    ]));
  }
  showWorkDialog(image ? "Preview" : "File details", file.name, body, {
    closeId: "preview-close", closeLabel: "Close preview", closeInventory: "preview.close", dismiss, wide: image,
  });
}

const transfers = [];
let transfersCollapsed = false;
let transferTimer;
const terminal = ["done", "cancelled"];
const transfersForOwner = () => transfers.filter(transfer => transfer.owner === currentOwner());
const accountReserved = owner => transfers.filter(transfer => transfer.owner === owner && !terminal.includes(transfer.state))
  .reduce((sum, transfer) => sum + transfer.size, 0n);
const transferStats = () => {
  const rows = transfers.filter(row => row.owner === demoProfile.id);
  const running = rows.filter(row => !terminal.includes(row.state));
  return {
    active: running.length, reserved: accountReserved(demoProfile.id),
    done: rows.filter(row => row.state === "done").length,
    stopped: rows.filter(row => row.state === "cancelled").length, entries: rows.length,
  };
};

function beginTransfers(files, parent) {
  transfersCollapsed = false;
  for (const file of files) {
    transfers.push({
      id: "transfer-" + nextDemoId++, owner: currentOwner(), parent, file, name: file.name,
      size: BigInt(file.size), state: "queued", sent: 0, attempted: false,
    });
  }
  renderTransfers();
  scheduleTransfers();
}

function addTransferFixtures() {
  if (!demoSession) { goRoute("/login"); return; }
  if (!["/files", "/search", "/shares", "/trash"].includes(currentPage) && !currentPage.startsWith("/folders/")) goRoute("/files");
  beginTransfers([new File(["Local review fixture\n"], "Review attachment.txt", { type: "text/plain" }),
    new File(["Local retry fixture\n"], "Retry-demo.txt", { type: "text/plain" })], folderId);
  transfers.push({
    id: "transfer-" + nextDemoId++, owner: currentOwner(), parent: folderId, name: "Original.txt",
    size: 9n, state: "paused", sent: 40, attempted: true,
  });
  renderTransfers();
}

function scheduleTransfers() {
  if (transferTimer) return;
  transferTimer = setTimeout(tickTransfers, 190);
}

function commitTransfer(transfer) {
  if (transfer.committedId) return;
  const parent = transfer.parent ? ownedFile(transfer.parent) : null;
  const account = demoSession.account;
  if (transfer.parent && (!parent || parent.deleted || parent.kind !== "folder")) {
    transfer.state = "error";
    transfer.error = "The destination folder is unavailable.";
    return;
  }
  if (account.quota !== null && accountStorageUsed(account) + transfer.size > account.quota) {
    transfer.state = "error";
    transfer.error = "Storage quota exceeded.";
    return;
  }

  const extension = transfer.name.lastIndexOf(".");
  const base = extension > 0 ? transfer.name.slice(0, extension) : transfer.name;
  const suffix = extension > 0 ? transfer.name.slice(extension) : "";
  let name = transfer.name;
  let copy = 2;
  while (conflictingName(transfer.parent, name)) name = base + " (" + copy++ + ")" + suffix;
  let mime = transfer.file.type;
  if (!mime || mime === "application/octet-stream") {
    if (/\.jpe?g$/i.test(name)) mime = "image/jpeg";
    else if (/\.pdf$/i.test(name)) mime = "application/pdf";
  }
  const format = /^image\/(?:png|jpeg|gif|webp|avif)$/i.test(mime) ? "image" : mime === "application/pdf" ? "pdf" : "text";
  const id = "file-" + nextDemoId++;
  catalogItems.unshift({
    id, name, kind: "file", parent: transfer.parent, owner: transfer.owner,
    size: transfer.size, format, mime, url: URL.createObjectURL(transfer.file), created: new Date().toISOString(),
  });
  transfer.committedId = id;
  transfer.finalName = name;
  transfer.state = "done";
  transfer.file = null;
  renderFileProfile();
  if (!filesPage.hidden && byId("entry-screen").hidden) renderWorkspaceContent();
  return id;
}

function tickTransfers() {
  transferTimer = undefined;
  const rows = transfersForOwner();
  const current = rows.find(row => row.state === "uploading" || row.state === "awaiting") || rows.find(row => row.state === "queued");
  if (!current) return;
  let committedId;
  if (current.state === "queued") {
    const account = demoSession.account;
    const used = accountStorageUsed(account);
    if (account.quota !== null && used + current.size > account.quota) {
      current.error = "Storage quota exceeded.";
      current.state = "error";
    } else current.state = "uploading";
  } else if (current.state === "uploading") {
    current.sent = Math.min(100, current.sent + 13);
    if (!current.attempted && /retry-demo/i.test(current.name) && current.sent > 35) {
      current.attempted = true;
      current.error = "Interrupted — retry this demo transfer.";
      current.state = "error";
    } else if (current.sent === 100) {
      current.state = "awaiting";
      current.readyAt = Date.now() + 900;
    }
  } else if (Date.now() >= current.readyAt) {
    committedId = commitTransfer(current);
  }
  renderTransfers();
  if (committedId && fileView === "files" && current.parent === folderId &&
      !filesPage.hidden && byId("entry-screen").hidden && !workDialog.open && !drawer.open) {
    const card = findCardButton(committedId)?.closest(".file-card");
    const bounds = card?.getBoundingClientRect();
    if (bounds && (bounds.top < 0 || bounds.bottom > innerHeight)) {
      card.scrollIntoView({ block: "center", inline: "nearest" });
    }
  }
  if (rows.some(row => ["queued","uploading","awaiting"].includes(row.state))) scheduleTransfers();
}

function suspendTransfers(owner) {
  for (const transfer of transfers) {
    if (transfer.owner === owner && ["queued","uploading","awaiting"].includes(transfer.state)) transfer.state = "paused";
  }
}

function renderTransfers() {
  const panel = byId("upload-panel");
  if (!panel) return;
  const rows = transfersForOwner();
  const focused = panel.contains(document.activeElement) && document.activeElement.dataset.inventoryId;
  panel.hidden = !rows.length;
  if (!rows.length) { panel.replaceChildren(); return; }
  const heading = element("header", "section-header");
  const summary = element("div");
  const finished = rows.filter(row => row.state === "done").length;
  summary.append(element("h2", "", "Transfers"), element("small", "muted", finished + " of " + rows.length + " uploaded"));
  const toggle = iconControl(transfersCollapsed ? "Expand transfers" : "Collapse transfers", "chevron-down", "transfer.toggle", () => {
    transfersCollapsed = !transfersCollapsed;
    renderTransfers();
  }, "upload-toggle");
  toggle.setAttribute("aria-expanded", String(!transfersCollapsed));
  toggle.setAttribute("aria-controls", "upload-details");
  heading.append(summary, toggle);
  const detail = element("div", "transfer-details");
  detail.id = "upload-details";
  detail.hidden = detail.inert = transfersCollapsed;
  for (const row of rows) detail.append(transferRow(row));
  if (rows.every(row => terminal.includes(row.state))) detail.append(demoButton("Dismiss", "transfer.dismiss", () => {
    for (const row of rows) transfers.splice(transfers.indexOf(row), 1);
    renderTransfers();
    byId("admin-title").focus();
  }, "button quiet", "upload-dismiss"));
  panel.replaceChildren(heading, detail);
  installIcons(panel);
  if (focused) panel.querySelector(`[data-inventory-id="${CSS.escape(focused)}"]`)?.focus({ preventScroll: true });
}

function transferRow(row) {
  const card = element("article", "transfer-row");
  const title = element("div", "section-header");
  const labels = {
    queued: "Queued", uploading: "Uploading…", paused: "Paused", awaiting: "Awaiting server confirmation",
    error: row.error, cancelled: "Cancelled", done: "Uploaded",
  };
  const state = element("span", row.state === "error" ? "transfer-error" : "muted", labels[row.state]);
  state.setAttribute("role", "status");
  title.append(element("strong", "", row.finalName || row.name), state);
  const progress = element("progress");
  Object.assign(progress, { max: 100, value: row.sent });
  progress.setAttribute("aria-label", "Transfer progress for " + row.name);
  const confirmed = row.state === "done" ? row.size : BigInt(row.sent) * row.size / 100n;
  const rate = row.state === "uploading" && row.sent ? row.size * 13n * 1000n / 19000n : 0n;
  const remaining = rate ? (row.size - confirmed + rate - 1n) / rate : 0n;
  const timing = rate ? ` · ${bytes(rate)}/s · ~${remaining} s left` : "";
  const sent = element("small", "muted", `${bytes(confirmed)} of ${bytes(row.size)} · ${row.sent}%${timing} · ${displayPath(row.parent)}`);
  const exact = element("details", "byte-exact");
  exact.append(element("summary", "", "Exact bytes"), element("p", "", exactBytes(confirmed) + " / " + exactBytes(row.size)));
  const controls = element("div", "inline-actions");
  const picker = inventory(element("input"), "transfer.picker." + row.id);
  Object.assign(picker, { type: "file", hidden: true, tabIndex: -1 });
  picker.addEventListener("change", () => {
    const picked = picker.files[0];
    if (!picked || row.owner !== currentOwner() || !["paused", "error"].includes(row.state)) return;
    if (picked.name !== row.name || BigInt(picked.size) !== row.size) {
      row.state = "error";
      row.error = "Select the original file with the same name and size.";
      renderTransfers();
      return;
    }
    row.file = picked;
    row.state = "queued";
    renderTransfers();
    scheduleTransfers();
  });
  controls.append(picker);
  const action = (label, key, handler) => {
    const button = demoButton(label, "transfer." + key + "." + row.id, handler);
    button.dataset.action = key;
    controls.append(button);
  };
  if (["uploading","awaiting","queued"].includes(row.state)) action("Pause", "pause", () => {
    if (row.owner !== currentOwner() || !["uploading", "awaiting", "queued"].includes(row.state)) return;
    row.state = "paused";
    renderTransfers();
    document.querySelector(`[data-inventory-id="transfer.resume.${CSS.escape(row.id)}"]`)?.focus();
  });
  if (["paused","error"].includes(row.state)) action("Resume", "resume", () => {
    if (row.owner !== currentOwner() || !["paused", "error"].includes(row.state)) return;
    if (!row.file) { picker.click(); return; }
    row.state = "queued";
    renderTransfers();
    scheduleTransfers();
  });
  if (!terminal.includes(row.state)) action("Cancel", "cancel", () => {
    if (row.owner !== currentOwner() || terminal.includes(row.state)) return;
    row.state = "cancelled";
    row.file = null;
    renderTransfers();
    byId("upload-toggle")?.focus();
  });
  card.append(title, progress, sent, exact, controls);
  return card;
}
