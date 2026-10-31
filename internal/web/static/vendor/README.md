# Vendored browser assets

These files are served from the application binary through `embed.FS`; nothing is
loaded from a third-party CDN at runtime.

| File | Version | License |
|---|---|---|
| `tailwind.min.css` | Tailwind CSS 3.4.17 (built from `tailwind.config.js` + `assets/tailwind.input.css`) | MIT |
| `lucide.min.js` | Lucide 0.468.0 (UMD build) | ISC (`LUCIDE-LICENSE.txt`) |
| `InterVariable.woff2` | Inter 4.1 (variable font) | SIL OFL 1.1 (`INTER-LICENSE.txt`) |
| `pdfjs/pdf.min.js`, `pdfjs/pdf.worker.min.js` | PDF.js 3.11.174 | Apache-2.0 (`pdfjs/PDFJS-LICENSE.txt`) |

Rebuild the Tailwind file with `make assets` (requires the Tailwind standalone CLI).
