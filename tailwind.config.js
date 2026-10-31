/** Tailwind build configuration for the embedded web UI. */
module.exports = {
	darkMode: "class",
	content: [
		"./internal/web/templates/**/*.html",
		"./internal/web/static/js/**/*.js",
	],
	theme: {
		extend: {
			fontFamily: {
				sans: ["Inter", "ui-sans-serif", "system-ui", "sans-serif"],
			},
		},
	},
};
