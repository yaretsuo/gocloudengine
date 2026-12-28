"use strict";

// Construct each local midnight independently. Consecutive days need not
// have the same UTC offset, and a DST gap can include midnight itself.
function searchBoundary(day, through) {
	const date = new Date(day + "T00:00:00");
	if (through) { date.setHours(24, 0, 0, 0); }
	if (!Number.isFinite(date.getTime()) || date.getUTCFullYear() < 1 || date.getUTCFullYear() > 9999) {
		throw new Error("Choose a date within the supported calendar range.");
	}
	return date.toISOString();
}

function searchOptions(form) {
	const values = Object.fromEntries(new FormData(form));
	const { q, type, folder_id, unit, sort, direction } = values;
	const params = {};
	const labels = [];
	const label = name => form.elements.namedItem(name).selectedOptions[0].text;
	if (type) { params.type = type; labels.push(label("type")); }
	if (folder_id) { params.folder_id = folder_id; labels.push(label("folder_id")); }
	for (const key of ["min_size", "max_size"]) {
		if (!values[key]) { continue; }
		const bytes = BigInt(values[key]) * 1024n ** BigInt(form.elements.unit.selectedIndex);
		if (bytes > 9223372036854775807n) { throw new Error("Size exceeds the supported range."); }
		params[key] = String(bytes);
		labels.push(`${key === "min_size" ? "≥" : "≤"} ${values[key]} ${unit}`);
	}
	if (params.min_size && params.max_size && BigInt(params.min_size) > BigInt(params.max_size)) {
		throw new Error("Minimum size must be at most the maximum size.");
	}
	for (const [prefix, title] of [["created", "Created"], ["modified", "Modified"]]) {
		const start = prefix + "_from", end = prefix + "_before";
		if (values[start]) { params[start] = searchBoundary(values[start], false); }
		if (values[end]) { params[end] = searchBoundary(values[end], true); }
		if (params[start] && params[end] && params[start] >= params[end]) {
			throw new Error(`${title} dates must be in chronological order.`);
		}
		if (values[start] || values[end]) {
			const range = values[start] === values[end] ? values[start] : `${values[start] || "…"} – ${values[end] || "…"}`;
			labels.push(`${title} ${range}`);
		}
	}
	const filtered = labels.length > 0;
	if (!filtered && !q.trim()) { throw new Error("Enter a name or choose a filter."); }
	if (sort !== "created" || direction !== "desc") {
		Object.assign(params, { sort, direction });
		labels.push(label("sort") + (direction === "asc" ? " ↑" : " ↓"));
	}
	return { values, params, filtered, labels, location: label("folder_id") };
}

function showFilterSummary(options) {
	const summary = document.getElementById("filter-summary");
	const toggle = document.getElementById("filter-toggle");
	const labels = options?.labels ?? [];
	summary.hidden = !labels.length;
	toggle.classList.toggle("filtered", Boolean(labels.length));
	toggle.title = labels.length ? `Advanced search · ${labels.join(", ")}` : "Advanced search";
	toggle.setAttribute("aria-label", labels.length ? "Advanced search, filters active" : "Advanced search");
	summary.replaceChildren();
	for (const label of labels) {
		const chip = document.createElement("span");
		chip.textContent = chip.title = label;
		summary.appendChild(chip);
	}
	if (labels.length) {
		summary.appendChild(catalogButton("Reset filters", "btn btn-ghost", () => {
			showRouteSearch(catalog.query);
			toggle.focus();
		}));
	}
}

function bindAdvancedSearch() {
	const dialog = document.getElementById("advanced-search");
	const form = document.getElementById("filter-form");
	const fields = form.elements;
	const folder = fields.folder_id;
	const toggle = document.getElementById("filter-toggle");
	const more = document.getElementById("filter-more");
	const status = document.getElementById("folder-status");
	const error = document.getElementById("filter-error");
	let picker;
	function updateSize() {
		form.querySelector("fieldset").disabled = fields.namedItem("type").value === "folder";
	}
	function close() {
		picker?.controller.abort();
		picker = null;
		hideDialog(dialog, toggle);
		form.reset();
		folder.replaceChildren();
	}
	async function loadFolders() {
		const read = picker;
		const append = Boolean(read.cursor);
		const active = () => read === picker && read.epoch === session.read()?.epoch;
		const params = new URLSearchParams({ type: "folder", sort: "name", direction: "asc", limit: "100" });
		if (read.cursor) { params.set("cursor", read.cursor); }
		more.disabled = true;
		status.textContent = "Loading folders…";
		try {
			const result = await api("/api/v1/search?" + params, { signal: read.controller.signal });
			if (!active()) { return; }
			if (!result.ok) { throw new Error(); }
			for (const item of result.data.items) {
				if (read.seen.has(item.id)) { continue; }
				read.seen.add(item.id);
				folder.add(new Option(driveTitle + item.path, item.id));
			}
			read.cursor = result.data.next_cursor;
			status.textContent = "";
			more.textContent = "More folders";
			more.hidden = !read.cursor;
			if (append) { folder.focus(); }
		} catch {
			if (!active()) { return; }
			status.textContent = "Could not load folders.";
			more.textContent = "Retry";
			more.hidden = false;
		} finally {
			if (active()) { more.disabled = false; }
		}
	}
	toggle.addEventListener("click", () => {
		const options = catalog?.options;
		form.reset();
		error.hidden = true;
		more.hidden = true;
		folder.replaceChildren(new Option("Anywhere", ""), new Option(driveTitle + " (root)", "root"));
		picker = { controller: new AbortController(), epoch: session.read()?.epoch, seen: new Set() };
		const selected = options?.params.folder_id;
		if (selected && selected !== "root") {
			picker.seen.add(selected);
			folder.add(new Option(options.location, selected));
		}
		for (const [name, value] of Object.entries(options?.values ?? {})) {
			fields.namedItem(name).value = value;
		}
		fields.q.value = document.getElementById("global-search").value;
		updateSize();
		showDialog(dialog);
		form.scrollTop = 0;
		fields.q.focus();
		void loadFolders();
	});
	fields.namedItem("type").addEventListener("change", updateSize);
	more.addEventListener("click", loadFolders);
	document.getElementById("filter-close").addEventListener("click", close);
	document.getElementById("filter-reset").addEventListener("click", () => {
		close();
		showRouteSearch(document.getElementById("global-search").value.trim());
	});
	form.addEventListener("submit", event => {
		event.preventDefault();
		let options;
		try { options = searchOptions(form); }
		catch (failure) {
			error.textContent = failure.message;
			error.hidden = false;
			error.scrollIntoView({ block: "nearest" });
			return;
		}
		close();
		const term = options.values.q.trim();
		document.getElementById("global-search").value = term;
		showRouteSearch(term, false, options);
	});
	bindDialog(dialog, close);
	window.addEventListener("pagehide", () => {
		if (dialog.open) { close(); }
		clearTimeout(searchTimer);
		catalog?.controller.abort();
		if (catalog?.view === "search") {
			document.getElementById("global-search").value = "";
			document.getElementById("catalog-results").replaceChildren();
			showFilterSummary(null);
		}
	});
	return close;
}
