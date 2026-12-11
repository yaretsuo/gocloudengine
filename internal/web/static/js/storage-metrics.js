"use strict";

const StorageMetrics = (() => {
	const units = ["B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB"];
	const integers = new Intl.NumberFormat("en-US");
	const unitSpace = "\u00a0";

	function uint(value) {
		if (typeof value !== "string" || !/^\d{1,20}$/.test(value)) { return null; }
		const integer = BigInt(value);
		return integer <= 18446744073709551615n ? integer : null;
	}

	// Older API responses and browser inputs may carry safe JSON integers.
	function byteCount(value) {
		return Number.isSafeInteger(value) && value >= 0 ? BigInt(value) : uint(value);
	}

	function scaled(value, digits, trim = true) {
		const factor = 10n ** BigInt(digits);
		const fraction = String(value % factor).padStart(digits, "0");
		const suffix = trim ? fraction.replace(/0+$/, "") : fraction;
		return integers.format(value / factor) + (suffix ? "." + suffix : "");
	}

	function rounded(numerator, denominator) {
		return (numerator + denominator / 2n) / denominator;
	}

	function formatBytes(size, unlimited = false) {
		if (size === null) {
			return { text: unlimited ? "Unlimited" : "Unknown", exact: null };
		}
		const exact = integers.format(size) + unitSpace + "B";
		if (size < 1024n) { return { text: exact, exact: null }; }
		let unit = 1, divisor = 1024n;
		while (unit < units.length - 1 && rounded(size * 100n, divisor) >= 102400n) {
			divisor *= 1024n;
			unit++;
		}
		return { text: scaled(rounded(size * 100n, divisor), 2) + unitSpace + units[unit], exact };
	}

	return { byteCount, formatBytes, integers, rounded, scaled, uint, unitSpace };
})();
