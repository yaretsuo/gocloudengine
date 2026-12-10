"use strict";

const AdminMetrics = (() => {
	const { formatBytes, integers, rounded, scaled, uint, unitSpace } = StorageMetrics;
	const unknown = "Unknown";
	const decimals = new Intl.NumberFormat("en-US", { maximumFractionDigits: 2 });
	const microsPerSecond = 1000000n;

	function count(value) {
		if (Number.isSafeInteger(value) && value >= 0) { return integers.format(value); }
		const integer = uint(value);
		return integer === null ? unknown : integers.format(integer);
	}

	function counter(record, name) {
		return count(record?.[name + "_exact"] ?? record?.[name]);
	}

	function bytes(value, unlimited = false) {
		return formatBytes(uint(value), unlimited && value === null);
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
