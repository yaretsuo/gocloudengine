// The administration API uses exact decimal bytes, including zero and limits
// that aren't whole GiB. Never round an existing quota through Number.
function storageQuota(group, initial = null) {
	const ru = document.documentElement.lang === "ru";
	const gib = 1n << 30n;
	const limit = group.querySelector(".quota-limit input");
	const unit = group.querySelector("select");
	const custom = group.querySelector('[value="limited"]');
	if (initial != null) {
		const bytes = BigInt(initial);
		custom.checked = true;
		unit.value = bytes > 0n && bytes % gib === 0n ? "GiB" : "Bytes";
		limit.value = String(unit.value === "GiB" ? bytes / gib : bytes);
	}
	function validate() {
		const bytes = unit?.value === "Bytes";
		const valid = bytes
			? /^(0|[1-9][0-9]{0,18})$/.test(limit.value) && BigInt(limit.value) <= 9223372036854775807n
			: /^[1-9][0-9]{0,9}$/.test(limit.value) && BigInt(limit.value) <= 8589934591n;
		limit.setCustomValidity(valid || !custom.checked ? "" : bytes
			? "Enter a whole number from 0 to 9223372036854775807 bytes."
			: ru ? "Введите целое число от 1 до 8589934591 ГиБ." : "Enter a whole number from 1 to 8589934591 GiB.");
	}
	function update() {
		limit.parentElement.hidden = limit.disabled = !custom.checked;
		limit.required = custom.checked;
		limit.setAttribute("aria-label", unit?.value === "Bytes" ? "Quota in bytes" : ru ? "Лимит хранилища в ГиБ" : "Storage limit in GiB");
		validate();
	}
	group.addEventListener("change", update);
	limit.addEventListener("input", validate);
	update();
	return () => custom.checked ? String(BigInt(limit.value) * (unit?.value === "Bytes" ? 1n : gib)) : null;
}
