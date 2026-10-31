// Apply the saved theme before first paint. Loaded from /static so a strict
// Content-Security-Policy can forbid inline scripts.
try {
	if (localStorage.getItem("theme") === "dark") {
		document.documentElement.classList.add("dark");
	}
} catch (e) {
	/* localStorage can be unavailable in private mode */
}
