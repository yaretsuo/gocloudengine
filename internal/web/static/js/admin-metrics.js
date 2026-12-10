"use strict";

const AdminMetrics = (() => {
	const unknown = "Unknown";
	const units = ["B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB"];
	const integers = new Intl.NumberFormat("en-US");
	const decimals = new Intl.NumberFormat("en-US", { maximumFractionDigits: 2 });
	const unitSpace = "\u00a0";
	const microsPerSecond = 1000000n;

	function uint(value) {
		if (typeof value !== "string" || !/^\d{1,20}$/.test(value)) { return null; }
		const integer = BigInt(value);
		return integer <= 18446744073709551615n ? integer : null;
	}

	function count(value) {
		if (Number.isSafeInteger(value) && value >= 0) { return integers.format(value); }
		const integer = uint(value);
		return integer === null ? unknown : integers.format(integer);
	}

	function counter(record, name) {
		return count(record?.[name + "_exact"] ?? record?.[name]);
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

	function bytes(value, unlimited = false) {
		const size = uint(value);
		if (size === null) {
			return { text: unlimited && value === null ? "Unlimited" : unknown, exact: null };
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

	function formatDuration(wholeSeconds, hundredths) {
		const days = wholeSeconds / 86400n;
		const hours = wholeSeconds % 86400n / 3600n;
		const minutes = wholeSeconds % 3600n / 60n;
		if (days) { return `${integers.format(days)}d ${hours}h`; }
		if (hours) { return `${hours}h ${minutes}m`; }
		if (minutes) { return `${minutes}m ${wholeSeconds % 60n}s`; }
		if (hundredths === undefined) { return `${wholeSeconds}s`; }
		return scaled(hundredths, 2) + unitSpace + "s";
	}

	function uptime(seconds) {
		if (typeof seconds !== "number" || seconds < 0 || !Number.isSafeInteger(Math.floor(seconds))) { return unknown; }
		return formatDuration(BigInt(Math.floor(seconds)));
	}

	function duration(seconds) {
		if (typeof seconds !== "number" || seconds < 0 || !Number.isSafeInteger(Math.floor(seconds))) { return unknown; }
		const whole = BigInt(Math.floor(seconds));
		const hundredths = whole < 60n ? BigInt(Math.round(seconds * 100)) : 0n;
		return formatDuration(hundredths === 6000n ? 60n : whole, hundredths);
	}

	function cpuTime(value) {
		const usec = uint(value);
		if (usec === null) { return unknown; }
		const hundredths = rounded(usec, 10000n);
		const whole = usec / microsPerSecond;
		return formatDuration(hundredths === 6000n ? 60n : whole, hundredths);
	}

	function sampleInterval(usec) {
		return {
			text: integers.format(rounded(usec, microsPerSecond)) + "s sample",
			exact: scaled(usec, 6) + unitSpace + "s",
		};
	}

	function ratio(value) {
		const numerator = uint(value?.numerator);
		const denominator = uint(value?.denominator);
		return numerator && denominator ? { numerator, denominator } : null;
	}

	function vcpu(value) {
		const exact = ratio(value);
		if (exact) {
			const hundredths = rounded(exact.numerator * 100n, exact.denominator);
			return (hundredths === 0n ? "<0.01" : scaled(hundredths, 2)) + unitSpace + "vCPU";
		}
		if (typeof value !== "number" || !Number.isFinite(value) || value <= 0) { return unknown; }
		return (value < 0.005 ? "<0.01" : decimals.format(value)) + unitSpace + "vCPU";
	}

	return { bytes, count, counter, cpuTime, duration, ratio, rounded, sampleInterval, scaled, uint, uptime, vcpu };
})();
