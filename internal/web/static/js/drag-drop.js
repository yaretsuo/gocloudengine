"use strict";

const moveDataType = "application/x-gocloudengine-move";
let draggedItem;
let highlightedTarget;
let externalHover;
const handledDrops = new WeakSet();

function highlightDropTarget(target) {
	if (highlightedTarget === target) { return; }
	highlightedTarget?.classList.remove("drop-target");
	highlightedTarget = target;
	target?.classList.add("drop-target");
}

function showUploadHint(name) {
	const hint = document.getElementById("drop-hint");
	const text = name ? `Upload to ${name}` : "";
	if (hint.textContent !== text) { hint.textContent = text; }
	hint.hidden = !text;
}

function clearDropHighlight() {
	highlightDropTarget(null);
	document.getElementById("drop-zone").classList.remove("upload-current");
	showUploadHint("");
}

function cancelDirectoryDrag() {
	draggedItem?.card.classList.remove("is-dragging");
	draggedItem = null;
	externalHover = null;
	clearDropHighlight();
}

function internalDrag(transfer) {
	return Array.from(transfer?.types ?? []).includes(moveDataType);
}

function moveTargetFor(element) {
	const drag = draggedItem;
	if (!directoryIsOpen() || !drag?.card.isConnected || drag.epoch !== session.read()?.epoch
		|| drag.generation !== explorer.generation || drag.source !== currentFolderId || pendingMoves.has(moveKey(drag.kind, drag.id))) { return null; }
	const target = element.closest("[data-drop-folder]");
	if (!target) { return null; }
	const destination = target.dataset.dropFolder || null;
	if (drag.batch?.some(entry => entry.kind === "folder" && entry.item.id === destination)) { return null; }
	if (destination === drag.source || (drag.kind === "folder" && destination === drag.id)) { return null; }
	// Cards are direct children and breadcrumbs are ancestors of this catalog.
	// PostgreSQL checks the full tree again, including concurrent moves.
	return target;
}

function externalDropSelection(event) {
	if (!directoryIsOpen()) { return null; }
	const target = event.target.closest("[data-drop-folder]");
	const previous = externalHover?.target;

	// Rendering can remove a card under a stationary pointer. Keep that drop
	// unavailable instead of treating the newly exposed space as a destination.
	if (previous && !previous.isConnected
		&& externalHover.x === event.clientX && externalHover.y === event.clientY
		&& target?.dataset.dropFolder !== previous.dataset.dropFolder) { return null; }
	return { target, x: event.clientX, y: event.clientY };
}

async function moveDroppedItem(drag, destination) {
	const label = drag.kind === "folder" ? "Folder" : "File";
	try {
		const response = await moveItem(drag.kind, drag.id, destination, drag.source);
		if (session.read()?.epoch !== drag.epoch) { return; }
		if (!response.ok) {
			showStatus(`Could not move ${label.toLowerCase()}. ${errorMessage(response.data)}`, true);
			return;
		}
		refreshAfterMove(drag.kind, drag.source, destination);
		showStatus(`${label} moved.`);
	} catch {
		if (session.read()?.epoch !== drag.epoch) { return; }
		refreshAfterMove(drag.kind, drag.source, destination);
		showStatus("Could not confirm the move. Check both folders before trying again.", true);
	}
}

function bindDirectoryDrop() {
	const zone = document.getElementById("drop-zone");
	zone.addEventListener("dragstart", (event) => {
		const card = event.target.closest("[data-move-kind]");
		if (!card || !event.dataTransfer || !directoryIsOpen()) { return; }
		const { id, moveKind: kind } = card.dataset;
		const group = selectedEntries.size > 1 && selectedEntries.has(moveKey(kind, id));
		const entries = group ? [...selectedEntries.values()] : [cardEntries.get(card)];
		if (batchBusy() || !entries[0] || !batchPolicy(entries).move || entries.some(entry => pendingMoves.has(entry.key))) {
			event.preventDefault();
			cancelDirectoryDrag();
			return;
		}
		cancelDirectoryDrag();
		draggedItem = { card, kind, id, batch: group ? snapshotBatch(entries) : null, generation: explorer.generation, source: currentFolderId, epoch: session.read()?.epoch };
		card.classList.add("is-dragging");
		event.dataTransfer.effectAllowed = "move";
		event.dataTransfer.setData(moveDataType, "move");
	});

	const hover = (event) => {
		const transfer = event.dataTransfer;
		if (!transfer) { return; }
		if (internalDrag(transfer)) {
			const target = moveTargetFor(event.target);
			event.preventDefault();
			transfer.dropEffect = target ? "move" : "none";
			zone.classList.remove("upload-current");
			showUploadHint("");
			highlightDropTarget(target);
		} else if (Array.from(transfer.types).includes("Files")) {
			event.preventDefault();
			const selection = externalDropSelection(event);
			transfer.dropEffect = selection ? "copy" : "none";
			if (!selection) { clearDropHighlight(); return; }
			externalHover = selection;
			highlightDropTarget(selection.target);
			zone.classList.toggle("upload-current", !selection.target);
			showUploadHint(selection.target?.dataset.dropName ?? folderPath.at(-1)?.name ?? driveTitle);
		}
	};
	zone.addEventListener("dragenter", hover);
	zone.addEventListener("dragover", hover);
	zone.addEventListener("dragleave", (event) => {
		const next = event.relatedTarget;
		if (!next || !zone.contains(next)) {
			if (externalHover?.target?.isConnected !== false) { externalHover = null; }
			clearDropHighlight();
		} else if (!highlightedTarget?.contains(next)) {
			highlightDropTarget(null);
		}
	});

	zone.addEventListener("drop", (event) => {
		event.preventDefault();
		event.stopPropagation();
		const transfer = event.dataTransfer;
		if (!transfer || handledDrops.has(transfer)) { cancelDirectoryDrag(); return; }
		handledDrops.add(transfer);
		if (internalDrag(transfer)) {
			const target = moveTargetFor(event.target);
			const drag = draggedItem;
			cancelDirectoryDrag();
			if (!target) { return; }
			const id = target.dataset.dropFolder || null;
			if (drag.batch) {
				const path = target.matches("[data-move-kind]") ? [...folderPath, { id, name: target.dataset.dropName }]
					: folderPath.slice(0, folderPath.findIndex(folder => folder.id === id) + 1);
				if ((path.at(-1)?.id ?? null) === id) { openDirectoryBatch("move", drag.card, drag.batch, path); }
			} else { void moveDroppedItem(drag, id); }
			return;
		}
		const files = Array.from(transfer.files);
		const selection = files.length ? externalDropSelection(event) : null;
		const destination = selection && uploadDestination(selection.target);
		cancelDirectoryDrag();
		if (!files.length) { return; }
		if (!destination) { showStatus("The destination folder is unavailable.", true); return; }
		startUpload(files, destination);
	});

	// Prevent the browser from opening a local file dropped outside the catalog.
	window.addEventListener("dragover", (event) => { event.preventDefault(); });
	window.addEventListener("drop", (event) => {
		event.preventDefault();
		cancelDirectoryDrag();
	});
	window.addEventListener("dragend", cancelDirectoryDrag, true);
	window.addEventListener("blur", cancelDirectoryDrag);
}
