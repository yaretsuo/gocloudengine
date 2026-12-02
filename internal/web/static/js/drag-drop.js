"use strict";

const moveDataType = "application/x-gocloudengine-move";
let draggedItem;
let highlightedTarget;

function highlightMoveTarget(target) {
	if (highlightedTarget === target) { return; }
	highlightedTarget?.classList.remove("move-target");
	highlightedTarget = target;
	target?.classList.add("move-target");
}

function clearDropHighlight() {
	highlightMoveTarget(null);
	document.getElementById("drop-zone")?.classList.remove("drag-over");
}

function cancelDirectoryDrag() {
	draggedItem?.card.classList.remove("is-dragging");
	draggedItem = null;
	clearDropHighlight();
}

function internalDrag(transfer) {
	return Array.from(transfer?.types ?? []).includes(moveDataType);
}

function moveTargetFor(element) {
	const drag = draggedItem;
	if (!directoryIsOpen() || !drag?.card.isConnected || drag.epoch !== session.read()?.epoch
		|| pendingMoves.has(moveKey(drag.kind, drag.id))) { return null; }
	const target = element.closest("[data-move-target]");
	if (!target) { return null; }
	const destination = target.dataset.moveTarget || null;
	if (destination === drag.source || (drag.kind === "folder" && destination === drag.id)) { return null; }
	// Cards are direct children and breadcrumbs are ancestors of this catalog.
	// PostgreSQL checks the full tree again, including concurrent moves.
	return target;
}

async function moveDroppedItem(drag, destination) {
	const label = drag.kind === "folder" ? "Folder" : "File";
	try {
		const response = await moveItem(drag.kind, drag.id, destination);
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
		if (pendingMoves.has(moveKey(kind, id))) { event.preventDefault(); return; }
		cancelDirectoryDrag();
		draggedItem = { card, kind, id, source: currentFolderId, epoch: session.read()?.epoch };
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
			zone.classList.remove("drag-over");
			highlightMoveTarget(target);
		} else if (directoryIsOpen() && Array.from(transfer.types).includes("Files")) {
			event.preventDefault();
			transfer.dropEffect = "copy";
			zone.classList.add("drag-over");
		}
	};
	zone.addEventListener("dragenter", hover);
	zone.addEventListener("dragover", hover);
	zone.addEventListener("dragleave", (event) => {
		const next = event.relatedTarget;
		if (!next || !zone.contains(next)) { clearDropHighlight(); }
		else if (!highlightedTarget?.contains(next)) { highlightMoveTarget(null); }
	});

	zone.addEventListener("drop", (event) => {
		event.preventDefault();
		const transfer = event.dataTransfer;
		if (internalDrag(transfer)) {
			const target = moveTargetFor(event.target);
			const drag = draggedItem;
			cancelDirectoryDrag();
			if (target) { void moveDroppedItem(drag, target.dataset.moveTarget || null); }
			return;
		}
		cancelDirectoryDrag();
		if (transfer?.files.length) { startUpload(Array.from(transfer.files), uploadDestination()); }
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
