// Resolve the theme before loading stylesheets. The public pages also use this
// script, independently of the signed-in application.
(() => {
	const root = document.documentElement;
	const system = window.matchMedia("(prefers-color-scheme: dark)");
	let preference;
	let toggle;
	try { preference = localStorage.getItem("theme"); } catch { /* storage unavailable */ }

	function applyTheme() {
		const dark = preference === "dark" || (preference !== "light" && system.matches);
		root.classList.toggle("dark", dark);
		toggle?.setAttribute("aria-pressed", String(dark));
		toggle?.setAttribute("title", dark ? "Switch to light theme" : "Switch to dark theme");
	}

	applyTheme();
	system.addEventListener("change", applyTheme);
	document.addEventListener("DOMContentLoaded", () => {
		toggle = document.getElementById("theme-toggle");
		applyTheme();
		toggle?.addEventListener("click", () => {
			preference = root.classList.contains("dark") ? "light" : "dark";
			try { localStorage.setItem("theme", preference); } catch { /* storage unavailable */ }
			applyTheme();
		});
	});
})();
