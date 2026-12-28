"use strict";

const fs = require("node:fs");
const path = require("node:path");
const vendor = path.resolve(__dirname, "../internal/web/static/vendor");
const { icons } = require(path.join(vendor, "lucide.min.js"));

const names = [
	"archive", "arrow-down-to-line", "arrow-left", "arrow-right", "check", "chevron-down", "chevron-left", "chevron-right",
	"circle-alert", "cloud", "copy", "download", "ellipsis", "eye", "file", "file-text", "folder-closed",
	"folder-input", "folder-open", "folder-plus", "hard-drive", "home", "image", "info", "key-round", "link-2",
	"layout-grid", "list", "list-checks", "loader-circle", "lock-keyhole", "log-out", "mail", "maximize", "menu", "minimize", "minus", "moon", "move-horizontal", "music",
	"pencil", "plus", "rotate-ccw", "rotate-cw", "scan", "search", "shield-check", "sliders-horizontal", "star", "star-off", "sun", "trash-2", "upload", "user-round", "video", "x", "zoom-in", "zoom-out",
];

function node([tag, attributes, children]) {
	const attrs = Object.entries(attributes).map(([key, value]) => ` ${key}="${value}"`).join("");
	return `<${tag}${attrs}>${(children || []).map(node).join("")}</${tag}>`;
}

const symbols = names.map(name => {
	const key = name.split("-").map(part => part[0].toUpperCase() + part.slice(1)).join("");
	const [, { viewBox }, body] = icons[key];
	return `<symbol id="${name}" viewBox="${viewBox}">${body.map(node).join("")}</symbol>`;
});
const sprite = ['<svg xmlns="http://www.w3.org/2000/svg">', '<!-- Lucide 0.468.0, ISC. See LUCIDE-LICENSE.txt. -->', ...symbols, "</svg>", ""].join("\n");
const output = path.join(vendor, "lucide.svg");
if (process.argv.includes("--check")) {
	if (fs.readFileSync(output, "utf8") !== sprite) { throw new Error("Lucide sprite differs from the pinned source"); }
} else {
	fs.writeFileSync(output, sprite);
}
