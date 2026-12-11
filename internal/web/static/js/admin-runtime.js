"use strict";

const AdminRuntime = (() => {
	const { ratio, rounded, scaled, uint } = AdminMetrics;
	const interval = 15000;
	const timeout = 3000;
	const staleAfter = 45000;

	function cpuSample(data) {
		const time = uint(data?.sample_usec), usage = uint(data?.cpu_usage_usec);
		if (typeof data?.series_id !== "string" || !data.series_id || time === null || usage === null) { return null; }
		return { time, usage, series: data.series_id, capacity: ratio(data.cpu_capacity) };
	}

	function measure(previous, current) {
		const capacity = current.capacity;
		const basis = capacity ? "capacity" : "one_cpu";
		if (previous && previous.series === current.series && current.time <= previous.time) { return null; }
		const fresh = { text: "Measuring…", basis };
		if (!previous || previous.series !== current.series || current.usage < previous.usage) { return fresh; }
		const before = previous.capacity;
		const sameCapacity = before && capacity
			? before.numerator * capacity.denominator === capacity.numerator * before.denominator
			: before === capacity;
		const elapsed = current.time - previous.time;
		if (!sameCapacity || elapsed >= BigInt(staleAfter) * 1000n) { return fresh; }
		const delta = current.usage - previous.usage;
		const tenths = rounded(delta * 1000n * (capacity?.denominator ?? 1n), elapsed * (capacity?.numerator ?? 1n));
		const text = delta > 0n && tenths === 0n ? "<0.1%" : scaled(tenths, 1, false) + "%";
		return { basis, text, elapsed };
	}

	function poll({ read, publish, active, clock = globalThis }) {
		let running = false, generation = 0, pending, next, stale;
		let failures = 0, previous, lastSample, lastBasis;
		const unavailable = () => publish({ cpu: { text: "Unknown", basis: lastBasis }, lastSample });

		function pause() {
			running = false;
			generation++;
			clock.clearTimeout(next);
			clock.clearTimeout(stale);
			next = stale = undefined;
			pending?.abort();
			failures = 0;
			previous = lastSample = lastBasis = undefined;
			unavailable();
		}

		function resume() {
			if (running || !active()) { return; }
			running = true;
			if (!pending) { void sample(); }
		}

		async function sample() {
			next = undefined;
			if (!active()) { pause(); return; }
			const currentGeneration = generation;
			const controller = new AbortController();
			pending = controller;
			let delay = interval;
			const deadline = clock.setTimeout(() => controller.abort(), timeout);
			try {
				const data = await read(controller.signal);
				controller.signal.throwIfAborted();
				if (currentGeneration !== generation || !active()) { return; }
				failures = 0;
				const current = cpuSample(data);
				const cpu = current ? measure(previous, current) : { text: "Unknown", basis: lastBasis };
				if (cpu) {
					previous = current;
					if (current) {
						lastSample = clock.Date.now();
						lastBasis = cpu.basis;
					}
					publish({ cpu, data, lastSample });
					clock.clearTimeout(stale);
					stale = clock.setTimeout(() => {
						previous = undefined;
						unavailable();
					}, staleAfter);
				}
			} catch {
				if (currentGeneration === generation && active()) {
					delay = ++failures === 1 ? 30000 : 60000;
					if (lastSample === undefined) { unavailable(); }
				}
			} finally {
				clock.clearTimeout(deadline);
				pending = undefined;
				if (running) {
					if (!active()) { pause(); }
					else if (currentGeneration !== generation) { void sample(); }
					else { next = clock.setTimeout(sample, delay); }
				}
			}
		}

		return { pause, resume };
	}

	return { cpuSample, measure, poll };
})();
