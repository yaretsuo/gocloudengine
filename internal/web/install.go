package web

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"html/template"
	"net/http"
	"strconv"
	"time"

	"github.com/yaretsuo/gocloudengine/internal/administration"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"github.com/yaretsuo/gocloudengine/internal/resource"
)

var installTmpl = template.Must(template.ParseFS(templatesFS, "templates/install.html", "templates/quota.html", "templates/auth.html", "templates/brand.html"))

// Installation is enabled only by the OCI deployment.
type Installation struct {
	DB        database.Querier
	Admin     *administration.Service
	Passwords *resource.Pool
	TokenHash string
	Origin    string
}

// Entry directs the home page to setup and offers setup on the sign-in page only while pending.
func (i *Installation) Entry(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		pending, err := administration.InstallationPending(ctx, i.DB)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		if pending {
			if r.URL.Path == "/login" {
				renderLogin(w, r, true)
				return
			}
			http.Redirect(w, r, "/setup", http.StatusSeeOther)
			return
		}
		next(w, r)
	}
}

func (i *Installation) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	render := func(status int, message string) {
		renderInstallation(w, r, status, installationData{authView: authPage(r), Error: message, SetupURL: i.Origin + "/setup"})
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	pending, err := administration.InstallationPending(ctx, i.DB)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !pending {
		installationComplete(w, r)
		return
	}
	if r.Method == http.MethodGet {
		render(http.StatusOK, "")
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	origins, sites := r.Header.Values("Origin"), r.Header.Values("Sec-Fetch-Site")
	if (len(origins) != 0 && (len(origins) != 1 || origins[0] != i.Origin)) ||
		(len(sites) != 0 && (len(sites) != 1 || sites[0] != "same-origin" || len(origins) != 1)) {
		http.Error(w, "Unexpected setup origin", http.StatusForbidden)
		return
	}
	controller := http.NewResponseController(w)
	if err := controller.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		httpx.WriteError(w, r, err)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	if err := r.ParseForm(); err != nil {
		render(http.StatusBadRequest, "Invalid setup form.")
		return
	}
	token := r.PostForm.Get("token")
	digest := sha256.Sum256([]byte(token))
	if len(r.PostForm["token"]) != 1 || len(token) != 64 || subtle.ConstantTimeCompare([]byte(hex.EncodeToString(digest[:])), []byte(i.TokenHash)) != 1 {
		render(http.StatusForbidden, "Invalid setup token.")
		return
	}
	if r.PostForm.Get("password") != r.PostForm.Get("confirm_password") {
		render(http.StatusBadRequest, "Passwords do not match.")
		return
	}
	quota := resource.UnlimitedQuota
	mode, raw := r.PostForm.Get("quota_mode"), r.PostForm.Get("quota_gib")
	if len(r.PostForm["quota_mode"]) > 1 || len(r.PostForm["quota_gib"]) > 1 ||
		(mode != "" && mode != "limited" && mode != "unlimited") || (mode == "unlimited" && raw != "") {
		render(http.StatusBadRequest, "Invalid storage quota.")
		return
	}
	if raw != "" || mode == "limited" {
		n, err := strconv.ParseInt(raw, 10, 34)
		if err != nil || n <= 0 || strconv.FormatInt(n, 10) != raw {
			render(http.StatusBadRequest, "Enter a whole number from 1 to 8589934591 GiB.")
			return
		}
		quota = n << 30
	}
	err = i.Admin.Bootstrap(ctx, r.PostForm.Get("email"), r.PostForm.Get("password"), quota, i.Passwords)
	if err == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if apperr.IsNotFound(err) {
		installationComplete(w, r)
		return
	}
	var unknown *administration.CommitOutcomeUnknown
	if errors.As(err, &unknown) {
		httpx.WriteError(w, r, apperr.New(http.StatusInternalServerError, "commit_outcome_unknown", unknown.Error()))
		return
	}
	var appError *apperr.Error
	if errors.As(err, &appError) && appError.Status < 500 {
		render(appError.Status, appError.Message)
		return
	}
	httpx.WriteError(w, r, err)
}

func installationComplete(w http.ResponseWriter, r *http.Request) {
	// Login verifies the browser's bearer session and continues to the account’s start page.
	destination := "/login"
	if r.Method == http.MethodGet {
		http.Redirect(w, r, destination, http.StatusSeeOther)
		return
	}
	// A stale browser submission still gets the closed POST status. Never
	// reissue a form after losing the bootstrap race.
	if r.Header.Get("Sec-Fetch-Dest") == "document" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		if err := installTmpl.ExecuteTemplate(w, "complete", destination); err != nil {
			httpx.LoggerFrom(r.Context()).Error("write setup completion", "error", err)
		}
		return
	}
	http.NotFound(w, r)
}

type installationData struct {
	authView
	SetupURL string
	Error    string
}

func renderInstallation(w http.ResponseWriter, r *http.Request, status int, data installationData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	data.Wizard = true
	if err := installTmpl.Execute(w, data); err != nil {
		httpx.LoggerFrom(r.Context()).Error("write setup page", "error", err)
	}
}
