// Resolve the theme before loading stylesheets. The public pages also use this
// script, independently of the signed-in application.
(() => {
	const root = document.documentElement;
	const system = window.matchMedia("(prefers-color-scheme: dark)");
	let preference;
	let toggle;
	let transitionTimer;
	try { preference = localStorage.getItem("theme"); } catch { /* storage unavailable */ }

	function applyTheme(animate = false) {
		const dark = preference === "dark" || (preference !== "light" && system.matches);
		if (animate && root.classList.contains("dark") !== dark) {
			const duration = Number.parseFloat(getComputedStyle(root).getPropertyValue("--motion-theme"));
			clearTimeout(transitionTimer);
			root.classList.toggle("theme-changing", duration > 0);
			if (duration > 0) {
				transitionTimer = setTimeout(() => root.classList.remove("theme-changing"), duration);
			}
		}
		root.classList.toggle("dark", dark);
		toggle?.setAttribute("aria-pressed", String(dark));
		const ru = root.lang === "ru";
		toggle?.setAttribute("title", ru ? (dark ? "Включить светлую тему" : "Включить тёмную тему") :
			dark ? "Switch to light theme" : "Switch to dark theme");
	}

	applyTheme();
	system.addEventListener("change", () => applyTheme(true));
	document.addEventListener("DOMContentLoaded", () => {
		toggle = document.getElementById("theme-toggle");
		applyTheme();
		toggle?.addEventListener("click", () => {
			preference = root.classList.contains("dark") ? "light" : "dark";
			try { localStorage.setItem("theme", preference); } catch { /* storage unavailable */ }
			applyTheme(true);
		});
	});
})();
