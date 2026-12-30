package web

import (
	"mime"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/files"
)

func TestLoginPageRendersWithTotpField(t *testing.T) {
	h := NewHandler()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/login?email=alice@example.com", nil)
	h.Login(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	require.Contains(t, body, "Sign in")
	require.Contains(t, body, "Two-factor code")
	require.Contains(t, body, `value="alice@example.com"`)
}

func TestLoginPageRendersWithoutTotpField(t *testing.T) {
	h := NewHandler()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/login?email=alice@example.com", nil)
	h.Login(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	require.Contains(t, body, `id="totp-group"`)
	require.Contains(t, body, `class="hidden"`)
	require.Contains(t, body, `id="totp"`)
	require.Contains(t, body, `name="totp"`)
	require.Contains(t, body, `id="login-submit"`)
}

func TestLoginPageScriptWiresTOTPFlow(t *testing.T) {
	h := NewHandler()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/static/js/app.js", nil)
	h.Static(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	require.Contains(t, body, `"totp-group"`)
	require.Contains(t, body, `"Verify code"`)
	require.Contains(t, body, `totp_code: totp`)
}

func TestIndexRendersWithoutAuth(t *testing.T) {
	h := NewHandler()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	h.Index(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "text/html; charset=utf-8", rec.Header().Get("Content-Type"))
	body := rec.Body.String()
	require.Contains(t, body, `<div id="app"`)
	require.Contains(t, body, `id="preview-modal"`)
	require.Contains(t, body, `id="preview-image"`)
	require.Contains(t, body, `id="preview-pdf-wrap"`)
	require.Contains(t, body, `id="media-preview"`)
	require.Contains(t, body, `id="text-preview"`)
	require.Contains(t, body, `src="/static/js/preview-media.js"`)
	require.Contains(t, body, `src="/static/js/preview-transport.js"`)
	require.Contains(t, body, `src="/static/js/preview-image.js"`)
	require.Contains(t, body, `src="/static/js/image-viewer.js"`)
	require.Contains(t, body, `src="/static/js/preview-pdf.js"`)
	require.Contains(t, body, `src="/static/js/pdf-search.js"`)
	require.Contains(t, body, `id="pdf-canvas"`)
	require.Contains(t, body, `id="pdf-prev"`)
	require.Contains(t, body, `id="pdf-next"`)
	require.Contains(t, body, `id="pdf-page-info"`)
	require.Contains(t, body, `id="pdf-zoom-in"`)
	require.Contains(t, body, `id="pdf-zoom-out"`)
	require.Contains(t, body, `id="pdf-download"`)
	require.Contains(t, body, `id="preview-spinner"`)
	require.Contains(t, body, `id="preview-close"`)
	require.Contains(t, body, `id="preview-image" class="preview-image"`)
	css, err := StaticFS.ReadFile("static/css/app.css")
	require.NoError(t, err)
	require.Regexp(t, `\.preview-image\s*\{[^}]*max-width:\s*100%;[^}]*max-height:\s*100%;[^}]*object-fit:\s*contain`, string(css))
	require.Contains(t, body, `rounded-full`)
	// PDF.js is loaded lazily as an ES module; no legacy UMD bundle remains.
	require.NotContains(t, body, `/static/vendor/pdfjs/pdf.min.js`)
}

func TestAppJSWiresPreviewFlow(t *testing.T) {
	h := NewHandler()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/static/js/app.js", nil)
	h.Static(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	require.Contains(t, body, "function openPreview")
	require.Contains(t, body, "function closePreview")
	require.Contains(t, body, "fetchWithAuth")
	require.Contains(t, body, "URL.createObjectURL")
	require.Contains(t, body, "URL.revokeObjectURL")
	require.Contains(t, body, "application/pdf")
	require.Contains(t, body, `mime.startsWith("image/")`) // Workspace icon only.
	require.Contains(t, body, "PreviewImage.supports(mime)")
	require.Contains(t, body, "PreviewImage.inspect(bytes, mime,")
	require.Contains(t, body, `await import("/static/vendor/pdfjs/pdf.min.mjs")`)
	require.Contains(t, body, "getDocument")
	require.Contains(t, body, `workerSrc = "/static/js/preview-pdf-worker.mjs"`)
	worker, err := StaticFS.ReadFile("static/js/preview-pdf-worker.mjs")
	require.NoError(t, err)
	require.Contains(t, string(worker), `export * from "/static/vendor/pdfjs/pdf.worker.min.mjs"`)
	require.Contains(t, body, "createPreviewTransport(")
	require.Contains(t, body, "isEvalSupported: false")
	require.Contains(t, body, "useWasm: false")
	require.Contains(t, body, "destroyPDFTask(pdfLoadingTask)")
	pdf, err := StaticFS.ReadFile("static/js/preview-pdf.js")
	require.NoError(t, err)
	require.Contains(t, string(pdf), `element("canvas")`)
	require.Contains(t, body, `"preview-pdf-wrap"`)
}

func TestStaticServesEmbeddedAsset(t *testing.T) {
	h := NewHandler()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/static/css/app.css", nil)
	h.Static(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "text/css; charset=utf-8", rec.Header().Get("Content-Type"))
	require.True(t, strings.Contains(rec.Body.String(), "--accent"))
}

func TestStaticServesVendoredAssets(t *testing.T) {
	h := NewHandler()

	for _, path := range []string{
		"/static/vendor/tailwind.min.css",
		"/static/vendor/lucide.min.js",
		"/static/vendor/lucide.svg",
		"/static/vendor/InterVariable.woff2",
		"/static/vendor/pdfjs/pdf.min.mjs",
		"/static/vendor/pdfjs/pdf.worker.min.mjs",
		"/static/js/preview-pdf-worker.mjs",
		"/static/js/preview-pdf.js",
		"/static/js/preview-media.js",
		"/static/js/pdf-search.js",
		"/static/js/preview-image.js",
		"/static/js/image-viewer.js",
		"/static/vendor/pdfjs/cmaps/Adobe-Japan1-UCS2.bcmap",
		"/static/vendor/pdfjs/standard_fonts/LiberationSans-Regular.ttf",
		"/static/vendor/pdfjs/wasm/jbig2_nowasm_fallback.js",
		"/static/vendor/pdfjs/wasm/openjpeg_nowasm_fallback.js",
		"/static/js/theme-init.js",
	} {
		t.Run(path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, path, nil)
			h.Static(rec, req)

			require.Equal(t, http.StatusOK, rec.Code)
			require.NotEmpty(t, rec.Body.Bytes())
			if strings.HasSuffix(path, ".mjs") || strings.HasSuffix(path, ".js") {
				kind, _, err := mime.ParseMediaType(rec.Header().Get("Content-Type"))
				require.NoError(t, err)
				require.Contains(t, []string{"text/javascript", "application/javascript"}, kind, "ES modules require a JavaScript MIME type with nosniff")
			}
		})
	}
}

func TestLegacyPDFBundlesAreNotServed(t *testing.T) {
	for _, path := range []string{"/static/vendor/pdfjs/pdf.min.js", "/static/vendor/pdfjs/pdf.worker.min.js"} {
		rec := httptest.NewRecorder()
		NewHandler().Static(rec, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, http.StatusNotFound, rec.Code)
	}
}

func TestSetupPageRenders(t *testing.T) {
	h := NewHandler()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/settings/2fa", nil)
	h.Setup(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	require.Contains(t, body, "Two-factor authentication")
	require.Contains(t, body, `id="setup-form"`)
	require.Contains(t, body, `id="setup-step"`)
	require.Contains(t, body, `hidden`)
	require.Contains(t, body, `id="qr-container"`)
	require.Contains(t, body, `id="setup-confirm"`)
	require.Contains(t, body, `id="setup-confirm-error"`)
	require.Contains(t, body, "/static/vendor/tailwind.min.css")
	require.Contains(t, body, "/static/vendor/lucide.svg#shield-check")
}

func TestStartPageLanguages(t *testing.T) {
	for _, tt := range []struct{ lang, title, home, drive string }{
		{"en", "Start Page", "Home", "My Drive"},
		{"ru", "Стартовая страница", "Главная", "Мой диск"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/settings/2fa", nil)
		req.Header.Set("Accept-Language", tt.lang)
		rec := httptest.NewRecorder()
		NewHandler().Setup(rec, req)
		body := rec.Body.String()
		require.Contains(t, body, `lang="`+tt.lang+`"`)
		require.Contains(t, body, `href="#preferences"`)
		require.Contains(t, body, "<legend>"+tt.title+"</legend>")
		require.Contains(t, body, tt.home)
		require.Contains(t, body, tt.drive)
	}
}

func TestSharedDownloadPageRendersFileDetails(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/s/sample-token", nil)
	NewHandler().ShareDownload(rec, req, files.File{Name: "Design <draft> & notes.pdf", MIME: "application/pdf", Size: 2048})

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "text/html; charset=utf-8", rec.Header().Get("Content-Type"))
	require.Contains(t, rec.Body.String(), "Design &lt;draft&gt; &amp; notes.pdf")
	require.Contains(t, rec.Body.String(), "application/pdf")
	require.Contains(t, rec.Body.String(), `data-bytes="2048">2048 B`)
	require.Contains(t, rec.Body.String(), `/static/js/storage-metrics.js`)
	require.Contains(t, rec.Body.String(), `id="theme-toggle"`)
	require.Contains(t, rec.Body.String(), `href="?download=1"`)
	require.NotContains(t, rec.Body.String(), "sample-token")
}

func TestLoginSetupLinkAndLanguage(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/login?setup=1&email=%22%3E%3Cscript%3E", nil)
	req.Header.Set("Accept-Language", "ru-RU, en;q=0.5")
	for _, pending := range []bool{false, true} {
		rec := httptest.NewRecorder()
		renderLogin(rec, req, pending)
		require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		body := rec.Body.String()
		require.Contains(t, body, `lang="ru"`)
		require.Contains(t, body, "Вход в аккаунт")
		require.Equal(t, pending, strings.Contains(body, `href="/setup"`))
		require.NotContains(t, body, "<script>")
		require.NotContains(t, body, "setup-token")
	}
}

func TestWizardUsesConfiguredOrigin(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "https://untrusted.invalid/setup?token=never-echo", nil)
	rec := httptest.NewRecorder()
	renderInstallation(rec, req, http.StatusOK, installationData{
		authView: authPage(req), SetupURL: "https://cloud.example.org/setup",
	})
	body := rec.Body.String()
	require.Contains(t, body, `lang="en"`)
	require.Contains(t, body, "https://cloud.example.org/setup")
	require.NotContains(t, body, "untrusted.invalid")
	require.NotContains(t, body, "never-echo")
	require.Contains(t, body, "docker compose exec app /app setup-token")
	require.Contains(t, body, "gce exec app /app setup-token")
	require.Equal(t, 1, strings.Count(body, `action="/setup"`))
	require.Contains(t, body, `type="password" name="token" autocomplete="off"`)
	require.NotContains(t, body, "Quota unit")
}

func TestBrandAssets(t *testing.T) {
	h := NewHandler()
	for _, path := range []string{"logo.svg", "favicon.svg", "waves.svg"} {
		rec := httptest.NewRecorder()
		h.Static(rec, httptest.NewRequest(http.MethodGet, "/static/"+path, nil))
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "image/svg+xml", rec.Header().Get("Content-Type"))
		require.NotContains(t, rec.Body.String(), "<script")
	}
}
