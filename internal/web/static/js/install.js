(() => {
	const form = document.querySelector('form[action="/setup"]');
	const login = form.dataset.login;
	storageQuota(form.querySelector(".storage-choice"));

	// Another tab can finish setup while this one is hidden. A local GET
	// /setup would replace our single-use CSRF session, so only check that
	// the listener still exists. The main origin decides whether setup is due.
	async function checkSetup() {
		if (document.hidden) { return; }
		try {
			const response = await fetch(login ? "/static/js/install.js" : "/setup", {
				method: login ? "HEAD" : "GET", redirect: "manual", cache: "no-store",
			});
			if (response.type === "opaqueredirect" || !response.ok) {
				location.replace(login || "/login");
			}
		} catch {
			if (login) { location.replace(login); }
		}
	}
	document.addEventListener("visibilitychange", checkSetup);
	window.addEventListener("pageshow", event => {
		if (event.persisted) { location.replace(login || "/setup"); }
	});
})();
