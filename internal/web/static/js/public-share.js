"use strict";

{
	const size = document.getElementById("public-file-size");
	const value = StorageMetrics.formatBytes(StorageMetrics.byteCount(size.dataset.bytes));
	size.textContent = value.text;
	if (value.exact) {
		const exact = document.getElementById("public-size-exact");
		exact.textContent = value.exact;
		exact.hidden = false;
	}
}
