(() => {
	const form = document.getElementById("install");
	const panels = [...document.querySelectorAll(".auth-panel section")];
	const steps = document.querySelectorAll(".steps li");
	const error = document.getElementById("install-error");
	const copyResult = document.getElementById("copy-result");
	const { token, email, password, confirm_password: confirmation } = form.elements;
	const text = (en, ru) => document.documentElement.lang === "ru" ? ru : en;
	let step = 0;
	let pending = false;
	storageQuota(form.querySelector(".storage-choice"));

	function show(index, message = "") {
		step = index;
		panels.forEach((panel, i) => {
			panel.hidden = i !== index;
			if (i === index) { steps[i].setAttribute("aria-current", "step"); }
			else { steps[i].removeAttribute("aria-current"); }
			steps[i].classList.toggle("done", i < index);
		});
		error.hidden = !message;
		error.textContent = message;
		copyResult.textContent = "";
		form.hidden = index === 3;
		if (index === 3) { form.reset(); }
		panels[index].querySelector("h1").focus();
		if (index === 1) { token.focus(); }
		if (index === 2) { email.focus(); }
	}

	document.getElementById("start").addEventListener("click", () => show(1));
	function next() {
		if (token.reportValidity()) { show(2); }
	}
	document.getElementById("next").addEventListener("click", next);
	token.addEventListener("keydown", event => {
		if (event.key === "Enter" && !event.isComposing) {
			event.preventDefault();
			next();
		}
	});
	for (const back of form.querySelectorAll(".step-actions .btn-ghost")) {
		back.addEventListener("click", () => show(step - 1));
	}
	for (const button of form.querySelectorAll(".command button")) {
		button.addEventListener("click", async () => {
			const code = button.previousElementSibling;
			try {
				await navigator.clipboard.writeText(code.textContent);
				copyResult.textContent = text("Copied", "Скопировано");
			} catch {
				window.getSelection().selectAllChildren(code);
				copyResult.textContent = text("Copy the selected text manually.", "Скопируйте выделенный текст вручную.");
			}
		});
	}

	form.addEventListener("submit", async event => {
		event.preventDefault();
		if (step !== 2 || pending) { return; }
		if (password.value !== confirmation.value) {
			error.textContent = text("Passwords do not match.", "Пароли не совпадают.");
			error.hidden = false;
			confirmation.focus();
			return;
		}
		// Only the final form POST verifies the token and creates the administrator.
		const body = new URLSearchParams(new FormData(form));
		pending = form.inert = true;
		form.setAttribute("aria-busy", "true");
		error.hidden = true;
		let response;
		try {
			response = await fetch(form.action, { method: "POST", body, mode: "same-origin", cache: "no-store", signal: AbortSignal.timeout(20000) });
		} catch { /* A lost response may follow a committed transaction. */ }
		finally {
			pending = form.inert = false;
			form.removeAttribute("aria-busy");
		}

		if (response?.ok && response.redirected && response.url === new URL("/login", location.origin).href) {
			show(3);
		} else if (response?.status === 404) {
			form.reset();
			location.replace("/login");
		} else if (response?.status === 403) {
			token.value = "";
			show(1, text("Check the setup token and server address.", "Проверьте токен настройки и адрес сервера."));
		} else if (response?.status === 400) {
			show(2, text("Check your email, password and quota.", "Проверьте почту, пароль и квоту."));
		} else if (response?.status === 429) {
			show(2, text("Too many attempts. Try again later.", "Слишком много попыток. Попробуйте позже."));
		} else {
			show(2, text("Could not confirm setup. Check the server before retrying.", "Не удалось подтвердить настройку. Проверьте сервер перед повторной попыткой."));
		}
	});

	document.addEventListener("visibilitychange", async () => {
		if (document.hidden || pending || step === 3) { return; }
		try {
			const response = await fetch("/setup", { redirect: "manual", cache: "no-store" });
			if (!pending && step !== 3 && response.type === "opaqueredirect") { location.replace("/login"); }
		} catch { /* The server checks installation state again on submit. */ }
	});
	window.addEventListener("pagehide", () => form.reset());
	window.addEventListener("pageshow", event => {
		if (event.persisted) { location.replace("/setup"); }
	});
})();
