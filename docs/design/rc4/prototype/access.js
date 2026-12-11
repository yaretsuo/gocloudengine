"use strict";

const entryContent = byId("entry-content");
const demoSetupToken = "gce-demo".repeat(8);
let demoSetupComplete = false;
let loginMessage = "";
let entryVersion = 0;

function startEntry(title, description = "") {
  const panel = element("div", "entry-card glass");
  const heading = element("h1", "", title);
  heading.tabIndex = -1;
  panel.append(heading);
  if (description) panel.append(element("p", "muted", description));
  entryContent.replaceChildren(panel);
  return panel;
}

function formMessage(domId) {
  const message = element("p", "notice is-error");
  if (domId) message.id = domId;
  message.hidden = true;
  message.setAttribute("role", "alert");
  return message;
}

function formSubmit(label, id, domId) {
  const submit = inventory(element("button", "button primary", label), id);
  submit.type = "submit";
  if (domId) submit.id = domId;
  return submit;
}

function accessForm(domId) {
  const form = element("form", "admin-dialog-form access-form");
  form.method = "dialog";
  if (domId) form.id = domId;
  return form;
}

function demoCode(label, inventoryId, id, required = true) {
  return demoField(label, inventoryId, {
    id, name: "code", type: "text", inputMode: "numeric", pattern: "[0-9]{6}",
    maxLength: 6, autocomplete: "one-time-code", required, className: "code-field",
  });
}

function demoPassword(account) {
  return account.changedPassword ? "local-next" : "local-demo";
}

function entryReturn(value) {
  if (!value) return "";
  const path = value.split("?")[0];
  const known = Object.hasOwn(routes, path)
    || ["/files","/search","/shares","/trash","/settings/2fa"].includes(path)
    || /^\/(?:files|folders)\/[a-z\d-]+$/i.test(path);
  return known ? value : "";
}

function finishDemoSignOut(after = "", message = "") {
  if (demoSession) {
    const { account, family } = demoSession;
    suspendTransfers(account.id);
    account.sessions = account.sessions.filter(item => item.id !== family);
  }
  demoSession = null;
  loginMessage = message;
  goRoute("/login" + (after ? "?return=" + encodeURIComponent(after) : ""), { replace: true });
}

function renderAccess(path, params) {
  entryVersion++;
  byId("entry-brand").hidden = path.startsWith("/s/");
  if (path === "/login") renderLogin(params);
  else if (path === "/setup") renderSetup();
  else if (path === "/settings/2fa") renderSettings(params);
  else renderPublicDownload(path.slice(3));
  const title = entryContent.querySelector("h1");
  document.title = title.textContent + " · GoCloudEngine";
  installIcons(entryContent);
}

function renderLogin(params) {
  const panel = startEntry("Sign in", "Use the fictional credentials shown below.");
  const version = entryVersion;
  const title = panel.querySelector("h1");
  title.id = "login-title";
  const form = accessForm("login-form");
  const email = demoField("Email", "login.email", { id: "email", name: "email", type: "email", value: params.get("email") || "", required: true, autocomplete: "username" });
  const password = demoField("Password", "login.password", { id: "password", name: "password", type: "password", required: true, autocomplete: "current-password" });
  const replacement = demoField("New password", "login.new-password", {
    id: "new-password", name: "replacement", type: "password", minLength: 8, maxLength: 1024, autocomplete: "new-password",
  });
  const code = demoCode("Two-factor code", "login.code", "totp");
  const hint = element("p", "demo-inputs");
  const submit = formSubmit("Sign in", "login.submit", "login-submit");
  const alert = formMessage("login-error");
  const back = demoButton("Back to sign in", "login.back", () => setStep("credentials", true), "button", "login-back");
  const entryLinks = element("div", "inline-actions");
  entryLinks.append(demoLink("Demo setup", "/setup"));
  if (demoSession) entryLinks.append(demoLink("Back to files", "/files"));
  form.append(email.wrapper, password.wrapper, replacement.wrapper, code.wrapper, hint, alert, modalButtons(back, submit));
  panel.append(form, entryLinks);
  let account;
  let step = "credentials";
  let changed = false;

  function setStep(next, focus = false) {
    step = next;
    email.wrapper.hidden = password.wrapper.hidden = next !== "credentials";
    email.control.disabled = password.control.disabled = next !== "credentials";
    password.control.value = "";
    replacement.wrapper.hidden = replacement.control.disabled = next !== "new-password";
    replacement.control.required = next === "new-password";
    replacement.control.value = "";
    code.wrapper.hidden = code.control.disabled = next !== "totp";
    code.control.value = "";
    back.hidden = next === "credentials";
    title.textContent = next === "credentials" ? "Sign in" : next === "new-password" ? "Change temporary password" : "Two-factor authentication";
    submit.textContent = next === "credentials" ? "Sign in" : next === "new-password" ? "Set password and sign in" : "Verify code";
    hint.textContent = next === "credentials" ? `${demoProfile.email} · local-demo · 123456. Accounts with a changed demo password use local-next.`
      : next === "new-password" ? "Use local-next as the new demo password." : "Use the fictional code 123456.";
    alert.hidden = true;
    if (next === "credentials") changed = false;
    if (focus) (next === "credentials" ? email.control : next === "new-password" ? replacement.control : code.control).focus();
  }

  function completeSignIn() {
    if (demoSession) {
      suspendTransfers(demoSession.account.id);
      demoSession.account.sessions = demoSession.account.sessions.filter(family => family.id !== demoSession.family);
    }
    if (changed) {
      account.temporary = false;
      account.changedPassword = true;
    }
    const family = createFamily(account.totp);
    account.sessions.unshift(family);
    demoSession = { account, family: family.id };
    form.reset();
    const requested = entryReturn(params.get("return"));
    goRoute(requested || (account.role === "admin" ? "/admin" : "/files"), { replace: true });
  }

  setStep("credentials");
  if (loginMessage) {
    notice(alert, loginMessage);
    loginMessage = "";
  }
  form.addEventListener("submit", async event => {
    event.preventDefault();
    if (submit.disabled) return;
    submit.disabled = back.disabled = true;
    const value = step === "credentials" ? password.control.value : step === "new-password" ? replacement.control.value : code.control.value;
    notice(alert, "Checking demo credentials…");
    await new Promise(resolve => setTimeout(resolve, 210));
    if (version !== entryVersion) return;
    submit.disabled = back.disabled = false;
    let message;
    if (step === "credentials") {
      account = accounts.find(candidate => candidate.email.toLowerCase() === email.control.value.trim().toLowerCase());
      if (!account || account.blocked || demoPassword(account) !== value) message = "That demo email or password is not available.";
      else if (account.temporary) { setStep("new-password", true); return; }
      else if (account.totp) { setStep("totp", true); return; }
      else { completeSignIn(); return; }
    } else if (step === "new-password") {
      if (value !== "local-next") message = "Enter the fictional new password local-next.";
      else {
        changed = true;
        if (account.totp) { setStep("totp", true); return; }
        completeSignIn();
        return;
      }
    } else if (value !== "123456") {
      message = "Enter the fictional 6-digit code.";
      code.control.select();
    } else { completeSignIn(); return; }
    notice(alert, message, "error");
  });
}

function renderSetup() {
  const panel = startEntry("Set up your cloud", "Create a local demonstration administrator.");
  if (demoSetupComplete) {
    panel.append(element("p", "notice", "Demo installation is complete."), demoLink("Sign in", "/login", null, "button"));
    return;
  }
  const form = accessForm("install-form");
  const token = demoField("Setup token", "install.token", { name: "token", type: "password", required: true, minLength: 64, maxLength: 64, autocomplete: "off" });
  const email = demoField("Email", "install.email", { name: "email", type: "email", required: true, maxLength: 254 });
  const password = demoField("Password", "install.password", { name: "password", type: "password", required: true, minLength: 8, maxLength: 1024, autocomplete: "new-password" });
  const quota = demoField("Storage quota (GiB)", "install.quota", { name: "quota_gib", type: "number", min: 1, max: 8589934591, step: 1 });
  const hint = element("p", "demo-inputs", "Demo token · " + demoSetupToken);
  const alert = formMessage("install-error");
  form.append(token.wrapper, hint, email.wrapper, password.wrapper, quota.wrapper, element("small", "muted", "Use local-demo as the password. Blank quota means unlimited."), alert,
    modalButtons(demoLink("Back to sign in", "/login", null, "button quiet"), formSubmit("Create account", "install.submit")));
  panel.append(form);
  form.addEventListener("submit", event => {
    event.preventDefault();
    const address = email.control.value.trim();
    const invalid = token.control.value !== demoSetupToken ? "Use the displayed demo setup token."
      : password.control.value !== "local-demo" ? "Use the fictional password local-demo."
        : accounts.some(account => account.email.toLowerCase() === address.toLowerCase()) ? "That demo email already exists." : "";
    if (invalid) {
      notice(alert, invalid, "error");
      return;
    }
    const account = {
      id: demoId(nextDemoId++), email: address, role: "admin", blocked: false,
      quota: quota.control.value ? BigInt(quota.control.value) * GiB : null,
      used: 0n, temporary: false, totp: false, sessions: [],
    };
    accounts.unshift(account);
    recordAudit("bootstrap_admin", account);
    demoSetupComplete = true;
    form.reset();
    finishDemoSignOut("/admin", "Demo installation complete. Sign in with " + address + ".");
  });
}

function renderSettings(params) {
  const account = demoSession.account;
  const panel = startEntry("Account settings", account.email);
  const returnTo = entryReturn(params.get("return"));
  const back = demoLink("Back to files", "/files", "settings.back", "back-link");
  panel.prepend(back);
  const section = element("section", "settings-section");
  const heading = element("h2", "", "Two-factor authentication");
  const state = element("p", "muted", account.totp ? "Enabled" : "Disabled");
  section.append(heading, state);
  panel.append(section);
  const verifyForm = accessForm("setup-form");
  const password = demoField("Password", "settings.password", { id: "password", name: "password", type: "password", required: true, autocomplete: "current-password" });
  const current = demoCode("Current authenticator code", "settings.current-code", "current-totp", account.totp);
  const error = formMessage("setup-error");
  const replacementNote = element("small", "muted", account.totp ? "Enter the current demo code to replace or disable 2FA." : "Leave the current code empty for first enrollment.");
  const disable = demoButton("Disable existing 2FA", "settings.disable", () => {
    if (!verified()) return;
    account.totp = false;
    account.sessions = [];
    finishDemoSignOut(returnTo, "Demo two-factor authentication disabled. Existing sessions were revoked.");
  }, "button", "disable-otp");
  disable.disabled = !account.totp;
  verifyForm.append(password.wrapper, current.wrapper, replacementNote,
    element("small", "muted", "Demo password " + demoPassword(account) + " · code 123456."), error,
    modalButtons(disable, formSubmit("Start enrollment", "settings.enroll")));
  section.append(verifyForm);

  function verified() {
    const okay = password.control.value === demoPassword(account) && (!account.totp || current.control.value === "123456");
    if (!okay) notice(error, "Enter the displayed fictional password and the current code if required.", "error");
    return okay;
  }

  verifyForm.addEventListener("submit", event => {
    event.preventDefault();
    if (!verified()) return;
    verifyForm.reset();
    verifyForm.hidden = true;
    const form = accessForm("setup-confirm");
    const code = demoCode("6-digit code", "settings.new-code", "setup-code");
    const feedback = formMessage("setup-confirm-error");
    const setup = element("div", "solid-panel fact-panel");
    setup.append(element("h2", "", "Enrollment preview"), element("p", "muted", "The QR and authenticator enrollment are simulated."),
      demoFacts([["Manual key", "GCE-RC4-DEMO"], ["Enrollment ID", account.id]]));
    form.append(setup, code.wrapper, element("small", "muted", "Enter demo code 123456."), feedback,
      modalButtons(formSubmit("Verify and enable", "settings.verify")));
    section.append(form);
    code.control.focus();
    form.addEventListener("submit", confirmation => {
      confirmation.preventDefault();
      if (code.control.value !== "123456") { notice(feedback, "That demo code is not valid.", "error"); return; }
      account.totp = true;
      account.sessions = [];
      suspendTransfers(account.id);
      demoSession = null;
      form.remove();
      state.textContent = "Enabled";
      const success = element("p", "notice is-success", "Two-factor authentication is enabled. All demo sessions were signed out. ");
      success.id = "setup-success";
      success.setAttribute("role", "status");
      success.tabIndex = -1;
      success.append(demoLink("Sign in again", "/login" + (returnTo ? "?return=" + encodeURIComponent(returnTo) : ""), "settings.sign-in"));
      section.append(success);
      success.focus();
    });
  });
}

function renderPublicDownload(id) {
  const share = publicShares.find(entry => entry.id === id);
  if (!share || !shareActive(share)) {
    startEntry("This link is unavailable", "Ask the person who shared the file for a new link.");
    return;
  }
  const file = findFile(share.item);
  const panel = startEntry(file.name, "Shared file");
  panel.append(byteValue(file.size), modalButtons(decorateIcon(demoButton("Download file", "public.download", () => downloadDemoFile(file), "button primary"), "download")));
}

byId("sign-out").addEventListener("click", () => finishDemoSignOut("", "You signed out of the demo."));
