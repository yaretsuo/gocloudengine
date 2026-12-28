"use strict";

const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const test = require("node:test");

process.env.TZ = "America/New_York";
const ui = vm.createContext({
	FormData: class {
		constructor(form) { return Object.entries(form.values); }
	},
});
vm.runInContext(fs.readFileSync(path.join(__dirname, "../../internal/web/static/js/advanced-search.js"), "utf8"), ui);

function options(values, scale = 0) {
	return ui.searchOptions({
		values: { q: "", sort: "created", direction: "desc", unit: "Bytes", ...values },
		elements: { namedItem: name => ({ selectedOptions: [{ text: name }] }), unit: { selectedIndex: scale } },
	});
}

test("calendar dates use each local midnight, including both DST changes", () => {
	const { params } = options({
		created_from: "2026-03-08", created_before: "2026-03-08",
		modified_from: "2026-11-01", modified_before: "2026-11-01",
	});
	assert.equal(params.created_from, "2026-03-08T05:00:00.000Z");
	assert.equal(params.created_before, "2026-03-09T04:00:00.000Z");
	assert.equal(params.modified_from, "2026-11-01T04:00:00.000Z");
	assert.equal(params.modified_before, "2026-11-02T05:00:00.000Z");
	assert.throws(() => options({ modified_from: "2026-11-02", modified_before: "2026-11-01" }));
	assert.throws(() => options({ created_before: "9999-12-31" }));
});

test("byte conversion is exact above Number.MAX_SAFE_INTEGER", () => {
	const result = options({ min_size: "0", max_size: "9223372036854775807" });
	assert.equal(result.params.max_size, "9223372036854775807");
	assert.equal(result.params.min_size, "0");
	assert.equal(options({ max_size: "2", unit: "GiB" }, 3).params.max_size, "2147483648");
	assert.throws(() => options({ max_size: "8589934592", unit: "GiB" }, 3));
	assert.throws(() => options({ min_size: "2", max_size: "1" }));
});

test("sort alone does not make an empty query searchable", () => {
	assert.throws(() => options({ q: " ", sort: "name" }));
	assert.equal(options({ q: "photo", sort: "name" }).filtered, false);
	assert.equal(options({ folder_id: "root" }).filtered, true);
	assert.equal(options({ type: "image" }).filtered, true);
});
