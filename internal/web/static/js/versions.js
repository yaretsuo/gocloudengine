"use strict";

const versionDialog = document.getElementById("versions");
const versionBody = document.getElementById("versions-body");
const versionActions = document.getElementById("versions-actions");
const versionStatus = document.getElementById("versions-status");
let versionRead;

function closeVersions() {
	if (!versionRead) { return; }
	const { trigger, controller } = versionRead;
	versionRead = null;
	controller.abort();
	hideDialog(versionDialog, trigger);
	versionBody.replaceChildren();
	versionActions.replaceChildren();
	versionStatus.textContent = document.getElementById("versions-name").textContent = "";
}

function versionChanged(id) {
	if (versionRead?.id === id) { closeVersions(); }
	if (preview.active?.id === id) { dismissPreview(); }
	thumbnailObserver?.invalidate();
	clearDirectorySelection();
	if (catalog) { showCatalog(catalog.view, catalog.query, false, catalog.options); }
	else if (baseView === "home") { void loadHomeFiles(); }
	else { void reloadListing("file", currentFolderId, true); }
}

async function openVersions(selection, mode) {
	closeVersions();
	const { item, trigger } = selection;
	const read = { id: item.id, trigger, controller: new AbortController(), epoch: session.read()?.epoch };
	versionRead = read;
	const current = () => versionRead === read && read.epoch === session.read()?.epoch;
	const signal = read.controller.signal;
	const path = "/api/v1/files/" + encodeURIComponent(item.id) + "/versions";
	const title = document.getElementById("versions-title");
	const button = (label, action, style = "ghost") => catalogButton(label, "btn btn-" + style, action);
	const back = () => button("Back", () => render("versions"), "secondary");
	const focus = () => document.getElementById("versions-close").focus();
	document.getElementById("versions-name").textContent = item.name;
	title.textContent = mode === "replace" ? "Replace file" : "Version history";
	versionStatus.textContent = "Loading versions…";
	showDialog(versionDialog);
	focus();
	let versions;
	try {
		const response = await api(path, { signal, cache: "no-store" });
		if (!current()) { return; }
		if (!response.ok || !response.data?.length) { throw new Error("Unable to load version history."); }
		versions = response.data;
		document.getElementById("versions-name").textContent = versions[0].name;
		render(mode);
	} catch (error) {
		if (current()) { versionStatus.textContent = errorMessage(error); }
	}

	function render(page) {
		versionBody.replaceChildren();
		versionActions.replaceChildren();
		versionDialog.querySelector(".modal-card").scrollTop = 0;
		if (page === "replace") {
			title.textContent = "Replace file";
			const picker = document.createElement("input");
			picker.type = "file";
			picker.hidden = true;
			const browse = button("Browse file", () => picker.click(), "secondary");
			const name = document.createElement("span");
			name.textContent = "No file selected";
			const field = document.createElement("div");
			field.className = "version-picker";
			field.append(browse, name, picker);
			versionBody.append("Keep the file name and save the current content in history. Existing public links will be revoked.", field);
			versionStatus.textContent = "The full size of the new file counts toward your quota.";
			const start = button("Replace", () => {
				if (!current() || !picker.files.length) { return; }
				const file = picker.files[0];
				closeVersions();
				startUpload([file], { epoch: read.epoch, folderId: null, target: item.id,
					generation: versions[0].generation, name: versions[0].name });
			}, "primary");
			start.disabled = true;
			picker.onchange = () => {
				start.disabled = !picker.files.length;
				name.textContent = name.title = picker.files[0]?.name || "No file selected";
				if (!start.disabled) { versionStatus.textContent = fileSize(picker.files[0]).text + " will be added to your storage."; }
			};
			versionActions.append(back(), start);
			browse.focus();
			return;
		}
		title.textContent = "Version history";
		let bytes = 0n;
		for (const version of versions) {
			const row = document.createElement("section");
			row.className = "version-row";
			const line = document.createElement("div");
			line.className = "version-line";
			const date = document.createElement("strong");
			const size = document.createElement("span");
			const stamp = catalogDates.format(new Date(version.created_at));
			date.textContent = version.archived_at ? stamp : "Current · " + stamp;
			size.textContent = fileSize(version).text;
			line.append(date, size);
			row.append(line);
			if (version.archived_at) {
				bytes += BigInt(version.size_exact ?? version.size);
				const file = { ...version, historical: true };
				const controls = document.createElement("div");
				controls.className = "version-controls";
				if (isPreviewable(file)) {
					controls.append(button("Preview", () => {
						closeVersions();
						void openPreview(file, trigger);
					}));
				}
				controls.append(button("Download", () => downloadFile(file)),
					button("Restore", () => confirmVersion(file, true)), button("Delete", () => confirmVersion(file, false)));
				const expiry = catalogTime("Expires", version.expires_at);
				expiry.className = "field-hint";
				row.append(expiry, controls);
			}
			versionBody.append(row);
		}
		versionStatus.textContent = (versions.length === 1 ? "No previous versions." : StorageMetrics.formatBytes(bytes).text + " in previous versions.") +
			" Up to 10 previous versions, kept for 30 days.";
		versionActions.append(button("Replace file", () => render("replace"), "primary"));
		focus();
	}

	function confirmVersion(file, restore) {
		title.textContent = restore ? "Restore version?" : "Delete version?";
		versionBody.replaceChildren(catalogTime("Uploaded", file.created_at), " · " + fileSize(file).text);
		versionStatus.textContent = restore ? "The current content will move to history. Existing public links will be revoked."
			: "This permanently removes the selected version. Storage is released after cleanup.";
		const body = JSON.stringify({ request_id: newUploadRequestID(), expected_generation: file.generation });
		const cancel = back();
		const submit = button(restore ? "Restore" : "Delete", async () => {
			if (!current()) { return; }
			cancel.disabled = submit.disabled = true;
			try {
				const result = await api(path + "/" + encodeURIComponent(file.version_id) + (restore ? "/restore" : ""),
					{ method: restore ? "POST" : "DELETE", body, signal });
				if (session.read()?.epoch !== read.epoch) { return; }
				if (!result.ok) { throw new Error(result.status === 409 ? "File changed. Reopen version history." : errorMessage(result.data)); }
				if (current()) { closeVersions(); }
				if (restore) { versionChanged(item.id); }
				void loadProfile();
				showStatus(restore ? "Version restored." : "Version scheduled for deletion.");
			} catch (error) {
				if (current()) { versionStatus.textContent = errorMessage(error); }
			} finally { cancel.disabled = submit.disabled = false; }
		}, restore ? "primary" : "danger");
		versionActions.replaceChildren(cancel, submit);
		cancel.focus();
	}
}

bindDialog(versionDialog, closeVersions);
document.getElementById("versions-close").addEventListener("click", closeVersions);
window.addEventListener("popstate", closeVersions);
