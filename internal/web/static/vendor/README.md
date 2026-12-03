# Vendored browser assets

These files are served from the application binary through `embed.FS`; nothing is
loaded from a third-party CDN at runtime.

| File | Version | License |
|---|---|---|
| `tailwind.min.css` | Tailwind CSS 3.4.17 (built from `tailwind.config.js` + `assets/tailwind.input.css`) | MIT |
| `lucide.svg`, `lucide.min.js` | Lucide 0.468.0 (runtime SVG sprite and pinned source UMD) | ISC (`LUCIDE-LICENSE.txt`) |
| `InterVariable.woff2` | Inter 4.1 (variable font) | SIL OFL 1.1 (`INTER-LICENSE.txt`) |
| `pdfjs/pdf.min.mjs`, `pdfjs/pdf.worker.min.mjs` + resources | PDF.js 6.5.438 | Apache-2.0 (`pdfjs/PDFJS-LICENSE.txt`) |

Rebuild the Tailwind file with `make assets` (requires the Tailwind standalone CLI).
Rebuild the Lucide sprite with `node assets/lucide-sprite.cjs` and verify it with
`node assets/lucide-sprite.cjs --check`. The app requests the sprite.

## Provenance and reproducible rebuilds

`assets/vendor.lock.json` records upstream package/version, license, file SHA-256
and transformations. Lucide matches the npm UMD asset after removing only its final
sourceMappingURL comment; PDF.js modules match `pdfjs-dist@6.5.438/legacy/build/`; resource files are copied without modification from the same npm archive; the Inter
font matches `rsms/inter` v4.1 `docs/font-files/InterVariable.woff2`.

The Tailwind **standalone Linux x64 CLI 3.4.17** URL and SHA-256 are locked in
`scripts/ci/tools.lock.json`. `make assets` downloads only that verified executable
and intentionally regenerates CSS; ordinary Go/Docker/release builds embed the
checked-in bytes without invoking Tailwind/Node. `make assets-check` rebuilds to a
temporary directory and compares bytes. No remote installer script or runtime CDN
is used. Playwright's Chromium is test-only, never in the production image.

For an update, obtain the release/package from its upstream repository/npm registry,
verify archive/checksum/provenance over authenticated upstream channels, compare
license and any transformations, update the lock and run asset checks/browser E2E.
For Tailwind changes explicitly regenerate CSS, inspect the diff and update its
SHA-256 in the asset lock. Do not update the bundled caniuse database implicitly.
Tailwind 3.4.17 reports an old bundled caniuse database; its fixed bytes are preserved.

Tool/image/Actions updates similarly change reviewed lock entries plus corresponding
Dockerfile/workflow pins; `make check` rejects mismatches. The release Go toolchain
comes from `go.mod`; Actions setup-go and Docker use that exact patch release. See
`docs/B7_IMPLEMENTATION.md` for verified sources and platform/reproducibility limits.

PDF.js **6.5.438** replaces the vulnerable 3.11.174 build (CVE-2024-4367).
The official `legacy/build` distribution supplies compatibility polyfills (including
`Math.sumPrecise`); this is still the patched 6.5.438 release.
`app.js` dynamically imports the ES module and configures the matching module
worker; the old UMD files are removed. The npm archive's SHA-512 is recorded in
`assets/vendor.lock.json` and was independently compared with official npm metadata
cached by the host. This is an integrity check, not a claim that registry signatures
or SLSA attestations were separately verified.

`cmaps/` and `standard_fonts/` are complete, with their upstream licenses.
`wasm/` contains only the upstream JPEG2000/JBIG2 **JavaScript** fallbacks and their
licenses. The application explicitly sets `useWasm:false`: strict CSP keeps
`script-src 'self'`, without `unsafe-eval` or `wasm-unsafe-eval`. ICC profiles use
PDF.js's built-in color-space fallback; this may have lower color fidelity than
WASM/qcms. No sandbox/QuickJS PDF scripting, renderer worker, source maps, WASM
binaries, npm optional canvas dependency or Node runtime is shipped.

The successful loading task remains owned by the preview until close; PDF.js 6
uses `PDFDocumentLoadingTask.destroy()` (not the removed document method).
See `docs/B7_IMPLEMENTATION.md` for focused test results and browser limitations.
The security policy has **no PDF exception**: any future HIGH still blocks.
