// Package web implements the server-rendered HTML UI of gocloudengine. The
// pages are plain html/template + vanilla JS assets embedded into the binary,
// so a single distroless binary ships the whole UI. All data operations go
// through the existing JSON API with the browser's coordinated session.
package web

import (
	"embed"
	"html/template"
	"net/http"
	"strconv"
	"strings"

	"golang.org/x/text/language"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

//go:embed templates
var templatesFS embed.FS

//go:embed static
var StaticFS embed.FS

var (
	loginTmpl = template.Must(template.ParseFS(templatesFS, "templates/login.html", "templates/auth.html", "templates/brand.html"))
	setupTmpl = template.Must(template.ParseFS(templatesFS, "templates/setup.html", "templates/brand.html"))
	indexTmpl = template.Must(template.ParseFS(templatesFS, "templates/index.html", "templates/brand.html"))
	adminTmpl = template.Must(template.ParseFS(templatesFS, "templates/admin.html", "templates/quota.html", "templates/brand.html"))
	shareTmpl = template.Must(template.ParseFS(templatesFS, "templates/share-download.html", "templates/share-unavailable.html", "templates/brand.html"))
)

// Handler serves the HTML pages of the web UI and the embedded static assets.
type Handler struct{}

// NewHandler serves embedded pages without depending on authentication state.
func NewHandler() *Handler { return &Handler{} }

// Static serves the embedded CSS/JS assets under /static/. The embed patterns
// keep the "static/" prefix, so the request path maps directly onto the FS key.
func (h *Handler) Static(w http.ResponseWriter, r *http.Request) {
	http.FileServer(http.FS(StaticFS)).ServeHTTP(w, r)
}

// Login renders the sign-in page. The TOTP group is always present but hidden;
// it is revealed by the client only after the backend asks for a second factor.
// This keeps the page independent of whether an email exists or has 2FA, and
// avoids an unauthenticated account-status lookup.
func (h *Handler) Login(w http.ResponseWriter, r *http.Request) {
	renderLogin(w, r, false)
}

func renderLogin(w http.ResponseWriter, r *http.Request, pending bool) {
	w.Header().Set("Cache-Control", "no-store")
	email := strings.TrimSpace(r.URL.Query().Get("email"))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := loginTmpl.ExecuteTemplate(w, "login.html", loginData{authView: authPage(r), Email: email, Pending: pending}); err != nil {
		httpx.WriteError(w, r, apperr.Internal(err))
	}
}

// Setup renders the two-factor enrollment page: the user enters credentials,
// the client then requests the enrollment challenge and confirms the code.
func (h *Handler) Setup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := setupTmpl.ExecuteTemplate(w, "setup.html", nil); err != nil {
		httpx.WriteError(w, r, apperr.Internal(err))
	}
}

// Index renders the main files page. The route is public: the page shell is
// served without a token, and the client redirects to /login when localStorage
// has no access token.
func (h *Handler) Index(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := indexTmpl.ExecuteTemplate(w, "index.html", nil); err != nil {
		httpx.WriteError(w, r, apperr.Internal(err))
	}
}

// Admin renders the administration shell. The API authorizes every request.
func (h *Handler) Admin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := adminTmpl.Execute(w, nil); err != nil {
		httpx.WriteError(w, r, apperr.Internal(err))
	}
}

var authLanguages = language.NewMatcher([]language.Tag{language.English, language.Russian})

type authView struct {
	Lang   string
	Wizard bool
}

func authPage(r *http.Request) authView {
	_, index := language.MatchStrings(authLanguages, r.Header.Get("Accept-Language"))
	return authView{Lang: []string{"en", "ru"}[index]}
}

func (a authView) Text(en, ru string) string {
	if a.Lang == "ru" {
		return ru
	}
	return en
}

type loginData struct {
	authView
	Pending bool
	Email   string
}

// ShareDownload renders metadata after the share capability has been checked.
func (h *Handler) ShareDownload(w http.ResponseWriter, r *http.Request, file files.File) {
	mime := file.MIME
	if mime == "" {
		mime = "Unknown"
	}
	data := struct {
		Name, MIME, SizeBytes string
	}{Name: file.Name, MIME: mime}
	if file.Size >= 0 {
		data.SizeBytes = strconv.FormatInt(file.Size, 10)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := shareTmpl.ExecuteTemplate(w, "share-download.html", data); err != nil {
		httpx.LoggerFrom(r.Context()).Error("write shared download page", "error", err)
	}
}

// ShareUnavailable is the same page for unknown, expired and revoked links.
func (h *Handler) ShareUnavailable(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	if r.Method == http.MethodHead {
		return
	}
	if err := shareTmpl.ExecuteTemplate(w, "share-download.html", nil); err != nil {
		httpx.LoggerFrom(r.Context()).Error("write unavailable link page", "error", err)
	}
}
