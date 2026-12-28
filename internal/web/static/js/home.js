"use strict";

let homeFilesRead;
let homeImagesSource = [];
let homeTransfersState = "loading";

function stopHomeFiles() {
	homeFilesRead?.abort();
}

async function loadHomeFiles() {
	stopHomeFiles();
	const read = new AbortController();
	homeFilesRead = read;
	const epoch = session.read()?.epoch;
	const current = () => !read.signal.aborted && session.read()?.epoch === epoch;
	const list = document.getElementById("home-files-list");
	const status = document.getElementById("home-files-status");
	const retry = document.getElementById("home-files-retry");
	if (document.activeElement === retry) { currentViewHeading().focus(); }
	retry.hidden = true;
	status.hidden = false;
	status.classList.remove("error");
	status.textContent = "Loading files…";
	homeImagesSource = [];
	thumbnailObserver?.clear("home");
	list.replaceChildren();
	try {
		const res = await api("/api/v1/files?limit=5", { signal: read.signal });
		if (!current()) { return; }
		if (!res.ok || !Array.isArray(res.data?.items)) { throw new Error("Could not load latest files"); }
		for (const file of res.data.items) {
			const visual = fileVisual(file);
			const row = document.createElement("li");
			const link = document.createElement("a");
			link.className = "home-file-link";
			link.href = `/files/${encodeURIComponent(file.id)}`;
			link.dataset.objectPath = link.pathname;
			link.addEventListener("click", followWorkspaceLink);
			const icon = document.createElement("span");
			icon.className = "file-icon";
			icon.innerHTML = iconMarkup(visual.icon);
			const name = document.createElement("span");
			name.className = "home-file-name";
			name.textContent = name.title = file.name;
			const date = document.createElement("span");
			date.className = "home-file-date";
			date.textContent = formatDate(file.created_at);
			link.append(icon, name, date);
			homeImagesSource.push({ kind: "file", item: file, control: link });
			row.append(link);
			list.append(row);
			thumbnailObserver?.watch(link, file, "home");
		}
		status.hidden = list.childElementCount > 0;
		if (!status.hidden) { status.textContent = "No files in My Drive root yet."; }
	} catch {
		if (!current()) { return; }
		status.textContent = "Could not load latest files.";
		status.classList.add("error");
		retry.hidden = false;
	}
}

function renderHomeTransfers(state = homeTransfersState) {
	homeTransfersState = state;
	const count = transfers.filter(transfer => !finishedTransfer(transfer)).length;
	const status = document.getElementById("home-transfers-status");
	let message;
	if (state === "loading") { message = "Checking uploads…"; }
	else if (count) { message = `${count} unfinished ${count === 1 ? "upload" : "uploads"}.`; }
	else { message = state === "error" ? "Could not check unfinished uploads." : "No unfinished uploads."; }
	if (state === "error" && count) { message += " Some uploads could not be checked."; }
	if (status.textContent !== message) { status.textContent = message; }
	const button = document.getElementById("home-transfers-open");
	if (!count && document.activeElement === button) { focusCurrentView(); }
	button.hidden = !count;
}

function bindHome() {
	document.getElementById("home-open-drive").addEventListener("click", followWorkspaceLink);
	document.getElementById("home-files-retry").addEventListener("click", () => void loadHomeFiles());
	document.getElementById("home-transfers-open").addEventListener("click", () => {
		showTransfers();
		document.getElementById("upload-toggle").focus();
	});
}
