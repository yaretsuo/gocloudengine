const { test } = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const app = new vm.Script(fs.readFileSync(path.join(__dirname, "../../internal/web/static/js/app.js"), "utf8"));

function workspace(pathname, state = null) {
	const session = { read: () => ({ access: "test", epoch: "one" }) };
	const location = { pathname, replace(url) { this.target = url; } };
	const context = vm.createContext({
		CloudSession: { create: () => session }, window: { addEventListener() {} },
		document: { addEventListener() {}, getElementById() { return {}; } },
		location, history: { state }, URLSearchParams,
	});
	app.runInContext(context);
	const navigation = [];
	const profile = Promise.withResolvers();
	context.loadProfile = () => profile.promise;
	context.initNavigation = url => navigation.push(url);
	context.renderHomeTransfers = () => {};
	context.restoreTransfers = () => true;
	return { context, navigation, profile, location };
}

test("fresh root waits for the profile and selects only a known view", async () => {
	for (const [value, path] of [["files", "/files"], ["home", "/"], ["//foreign.invalid", "/"], [null, "/"]]) {
		const { context, navigation, profile } = workspace("/");
		const ready = context.initIndex();
		assert.deepEqual(navigation, []);
		profile.resolve(value && { start_page: value });
		await ready;
		assert.deepEqual(navigation, [path]);
	}
});

test("restored Home and direct routes render immediately and ignore late preferences", async () => {
	const id = "00000000-0000-0000-0000-000000000001";
	for (const path of ["/", "/files", "/trash", "/shares", "/starred", "/folders/" + id, "/files/" + id]) {
		const { context, navigation, profile } = workspace(path, path === "/" ? { path, key: "prior" } : null);
		const ready = context.initIndex();
		assert.deepEqual(navigation, [path]);
		profile.resolve({ start_page: path === "/files" ? "home" : "files" });
		await ready;
		assert.deepEqual(navigation, [path]);
	}
});

test("login preserves allowlisted destinations and rejects external redirects", () => {
	const { context, location } = workspace("/login");
	for (const path of ["/", "/files", "/settings/2fa#preferences", "/admin/users", "/trash"]) {
		location.search = new URLSearchParams({ return: path }).toString();
		context.continueAfterSignIn();
		assert.equal(location.target, path);
	}
	location.search = "";
	context.continueAfterSignIn();
	assert.equal(location.target, "/");
	for (const invalid of ["//foreign.invalid", "https://foreign.invalid", "/settings/2fa#preferences/extra"]) {
		assert.equal(context.loginReturnPath(invalid), "/files");
	}
});
