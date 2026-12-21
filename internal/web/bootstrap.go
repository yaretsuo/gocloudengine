package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"mime"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/yaretsuo/gocloudengine/internal/administration"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"golang.org/x/time/rate"
)

// BootstrapStatusPath exposes onboarding state to the private gateway probe.
const BootstrapStatusPath = "/bootstrap-status"

const (
	bootstrapFormTTL      = 5 * time.Minute
	bootstrapFormCapacity = 128
)

type bootstrapSession struct {
	digest  [32]byte
	expires time.Time
}

type bootstrapForm struct {
	loginURL   string
	cookieName string
	mu         sync.Mutex
	sessions   map[string]bootstrapSession
}

func randomFormValue() (string, error) {
	var value [32]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(value[:]), nil
}

func (b *bootstrapForm) issue(w http.ResponseWriter, r *http.Request) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	for key, session := range b.sessions {
		if !session.expires.After(now) {
			delete(b.sessions, key)
		}
	}
	if cookie, err := r.Cookie(b.cookieName); err == nil {
		delete(b.sessions, cookie.Value)
	}
	if len(b.sessions) >= bootstrapFormCapacity {
		return "", errors.New("setup session capacity reached")
	}
	session, err := randomFormValue()
	if err != nil {
		return "", err
	}
	token, err := randomFormValue()
	if err != nil {
		return "", err
	}
	b.sessions[session] = bootstrapSession{digest: sha256.Sum256([]byte(token)), expires: now.Add(bootstrapFormTTL)}
	// #nosec G124 -- this short-lived CSRF cookie is restricted to the isolated loopback HTTP bootstrap; Secure would prevent supported HTTP clients from using it.
	http.SetCookie(w, &http.Cookie{Name: b.cookieName, Value: session, Path: "/setup", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, MaxAge: int(bootstrapFormTTL.Seconds())})
	return token, nil
}

func (b *bootstrapForm) consume(r *http.Request) bool {
	cookie, err := r.Cookie(b.cookieName)
	if err != nil || len(cookie.Value) != 64 || len(r.PostForm["csrf"]) != 1 || len(r.PostForm.Get("csrf")) != 64 {
		return false
	}
	digest := sha256.Sum256([]byte(r.PostForm.Get("csrf")))
	b.mu.Lock()
	defer b.mu.Unlock()
	session, ok := b.sessions[cookie.Value]
	if !ok || !session.expires.After(time.Now()) || subtle.ConstantTimeCompare(digest[:], session.digest[:]) != 1 {
		return false
	}
	delete(b.sessions, cookie.Value)
	return true
}

func (b *bootstrapForm) clear(w http.ResponseWriter) {
	// #nosec G124 -- expire the same loopback-only HTTP bootstrap cookie with its original attributes.
	http.SetCookie(w, &http.Cookie{Name: b.cookieName, Path: "/setup", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
}

// BootstrapRoute permits only the onboarding page and the assets used by it.
// Both the forwarding listener and the private router apply this allowlist.
func BootstrapRoute(method, path string) bool {
	if method == http.MethodPost {
		return path == "/setup"
	}
	if method != http.MethodGet && method != http.MethodHead {
		return false
	}
	switch path {
	case "/", "/setup":
		return method == http.MethodGet
	case "/static/js/install.js", "/static/js/quota.js", "/static/js/theme-init.js", "/static/vendor/tailwind.min.css", "/static/css/app.css",
		"/static/vendor/lucide.svg", "/static/vendor/InterVariable.woff2":
		return true
	default:
		return false
	}
}

// BootstrapHandler is mounted only on the dedicated Unix listener. The
// status endpoint is for the gateway's private lifecycle probe.
func (i *Installation) BootstrapHandler(address, publicURL string) http.Handler {
	_, port, _ := net.SplitHostPort(address)
	form := &bootstrapForm{loginURL: publicURL + "/login", cookieName: "gce_bootstrap_" + port,
		sessions: make(map[string]bootstrapSession)}
	post := httpx.RateLimit(rate.Every(12*time.Second), 5)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i.serve(w, r, form)
	}))
	assets := http.FileServer(http.FS(StaticFS))
	return httpx.SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !httpx.IsLocalUnixPeer(r.Context()) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		if r.Host != address || r.URL.RawQuery != "" || r.URL.ForceQuery || r.URL.RawPath != "" {
			http.Error(w, "Unexpected bootstrap request", http.StatusMisdirectedRequest)
			return
		}
		if r.URL.Path == BootstrapStatusPath && r.Method == http.MethodGet {
			ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			defer cancel()
			pending, err := administration.InstallationPending(ctx, i.DB)
			switch {
			case err != nil:
				w.WriteHeader(http.StatusServiceUnavailable)
			case pending:
				w.WriteHeader(http.StatusNoContent)
			default:
				w.WriteHeader(http.StatusGone)
			}
			return
		}
		if !BootstrapRoute(r.Method, r.URL.Path) {
			http.NotFound(w, r)
			return
		}
		origin, fetch := r.Header.Values("Origin"), r.Header.Values("Sec-Fetch-Site")
		if (len(origin) != 0 && (len(origin) != 1 || origin[0] != "http://"+address)) ||
			(len(fetch) != 0 && (len(fetch) != 1 || (fetch[0] != "same-origin" && fetch[0] != "none"))) {
			http.Error(w, "Unexpected setup origin", http.StatusForbidden)
			return
		}
		// Chromium also enforces form-action on redirects from a submitted
		// form. Permit the configured login destination alongside this origin.
		w.Header().Set("Content-Security-Policy", strings.Replace(w.Header().Get("Content-Security-Policy"),
			"form-action 'self';", "form-action 'self' "+form.loginURL+";", 1))
		// A no-referrer policy can turn the Origin of a browser form POST
		// into null. Preserve it for same-origin submissions while sending
		// no referrer to the separate login origin.
		w.Header().Set("Referrer-Policy", "same-origin")
		switch r.URL.Path {
		case "/":
			http.Redirect(w, r, "/setup", http.StatusSeeOther)
		case "/setup":
			if r.Method == http.MethodGet {
				i.serve(w, r, form)
				return
			}
			media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if len(origin) != 1 || origin[0] != "http://"+address || (len(fetch) != 0 && (len(fetch) != 1 || fetch[0] != "same-origin")) ||
				err != nil || media != "application/x-www-form-urlencoded" {
				http.Error(w, "Unexpected setup origin or form", http.StatusForbidden)
				return
			}
			post.ServeHTTP(w, r)
		default:
			assets.ServeHTTP(w, r)
		}
	}))
}
