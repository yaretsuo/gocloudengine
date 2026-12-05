"use strict";

const inventory = (node, id) => {
  if (id) node.dataset.inventoryId = id;
  return node;
};

function demoButton(text, id, action, className = "button", domId) {
  const button = inventory(element("button", className, text), id);
  button.type = "button";
  if (domId) button.id = domId;
  button.addEventListener("click", action);
  return button;
}

function demoLink(text, href, id, className = "") {
  const link = inventory(element("a", className, text), id);
  link.href = "#" + href;
  return link;
}

function demoIcon(name) {
  const icon = element("span");
  icon.dataset.icon = name;
  return icon;
}

function demoField(label, id, properties, options) {
  const wrapper = element("label", "field");
  const caption = element("span", "", label);
  const control = inventory(element(options ? "select" : "input"), id);
  Object.assign(control, properties);
  if (options) {
    control.append(...options.map(([value, name]) => {
      const option = element("option", "", name);
      option.value = value;
      return option;
    }));
    control.value = properties.value ?? "";
  }
  wrapper.append(caption, control);
  if (control.id) {
    caption.id = control.id + "-label";
    control.setAttribute("aria-labelledby", caption.id);
  } else if (options) control.setAttribute("aria-label", label);
  return { wrapper, control };
}

function demoFacts(pairs, className = "runtime-facts") {
  const facts = element("dl", className);
  for (const [label, value] of pairs) {
    const row = element("div");
    const definition = element("dd");
    definition.append(value);
    row.append(element("dt", "", label), definition);
    facts.append(row);
  }
  return facts;
}

function byteValue(value) {
  const result = element("span", "byte-value", bytes(value));
  if (value != null && bytes(value) !== exactBytes(value)) {
    const exact = element("details", "byte-exact");
    exact.append(element("summary", "", "Exact bytes"), element("span", "", exactBytes(value)));
    result.append(exact);
  }
  return result;
}

const shortDate = new Intl.DateTimeFormat("en-US", { dateStyle: "medium", timeStyle: "short" });
const demoDate = value => value ? shortDate.format(new Date(value)) : "Unknown";

const workDialog = byId("workspace-dialog");
const workDialogClose = byId("workspace-dialog-close");
let workDialogState;

function showWorkDialog(title, description, body, options = {}) {
  const previous = workDialogState;
  workDialogState = { trigger: options.trigger ?? previous?.trigger ?? document.activeElement, dismiss: options.dismiss };
  workDialog.classList.toggle("wide-dialog", Boolean(options.wide));
  byId("workspace-dialog-title").textContent = title;
  byId("workspace-dialog-description").textContent = description;
  byId("workspace-dialog-body").replaceChildren(body);
  workDialogClose.hidden = Boolean(options.hideClose);
  workDialogClose.id = options.closeId || "workspace-dialog-close";
  workDialogClose.setAttribute("aria-label", options.closeLabel || "Close dialog");
  inventory(workDialogClose, options.closeInventory || "");
  if (!options.closeInventory) delete workDialogClose.dataset.inventoryId;
  installIcons(workDialog);
  if (!workDialog.open) {
    workDialog.inert = false;
    workDialog.showModal();
  }
  workDialog.scrollTop = 0;
  (options.focus || (workDialogClose.hidden ? byId("workspace-dialog-title") : workDialogClose)).focus();
}

function hideWorkDialog(restoreFocus = true) {
  if (!workDialog.open) return;
  const trigger = workDialogState?.trigger;
  workDialogState = null;
  workDialog.close();
  workDialog.inert = true;
  if (restoreFocus) (trigger?.isConnected && trigger.getClientRects().length ? trigger : byId("admin-title")).focus({ preventScroll: true });
}

function dismissWorkDialog() {
  if (workDialogState?.dismiss) workDialogState.dismiss();
  else hideWorkDialog();
}
workDialogClose.addEventListener("click", dismissWorkDialog);
workDialog.addEventListener("cancel", event => { event.preventDefault(); dismissWorkDialog(); });
workDialog.addEventListener("click", event => { if (event.target === workDialog) dismissWorkDialog(); });
workDialog.addEventListener("keydown", trapTab);

function modalButtons(...controls) {
  const footer = element("footer", "modal-actions");
  footer.append(...controls);
  return footer;
}
