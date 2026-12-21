(() => {
	storageQuota(document.querySelector(".storage-choice"));
	async function checkSetup() {
		if (document.hidden) { return; }
		try {
			const response = await fetch("/setup", { redirect: "manual", cache: "no-store" });
			if (response.type === "opaqueredirect") { location.replace("/login"); }
		} catch { /* The server checks installation state again on submit. */ }
	}
	document.addEventListener("visibilitychange", checkSetup);
	window.addEventListener("pageshow", event => {
		if (event.persisted) { location.replace("/setup"); }
	});
})();
