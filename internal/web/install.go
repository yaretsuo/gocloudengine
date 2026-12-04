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

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

var installTmpl = template.Must(template.ParseFS(templatesFS, "templates/install.html"))

// Installation is enabled only by the OCI deployment.
type Installation struct {
	DB        database.Querier
	Tx        database.Transactor
	Passwords *resource.Pool
	TokenHash string
}

// InstallationPending reports whether the deployment can still create its first account.
func InstallationPending(ctx context.Context, db database.Querier) (bool, error) {
	var pending bool
	err := db.QueryRowContext(ctx, `SELECT NOT EXISTS (SELECT FROM gce_deploy.completed)
		AND NOT EXISTS (SELECT FROM public.users)`).Scan(&pending)
	return pending, err
}

// Login redirects to the setup wizard while installation is pending.
func (i *Installation) Login(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		pending, err := InstallationPending(ctx, i.DB)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		if pending {
			http.Redirect(w, r, "/setup", http.StatusSeeOther)
			return
		}
		next(w, r)
	}
}

func (i *Installation) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	pending, err := InstallationPending(ctx, i.DB)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !pending {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodGet {
		renderInstallation(w, r, http.StatusOK, "")
		return
	}

	controller := http.NewResponseController(w)
	if err := controller.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		httpx.WriteError(w, r, err)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	if err := r.ParseForm(); err != nil {
		renderInstallation(w, r, http.StatusBadRequest, "Invalid setup form.")
		return
	}
	token := r.PostForm.Get("token")
	digest := sha256.Sum256([]byte(token))
	if len(token) != 64 || subtle.ConstantTimeCompare([]byte(hex.EncodeToString(digest[:])), []byte(i.TokenHash)) != 1 {
		renderInstallation(w, r, http.StatusForbidden, "Invalid setup token.")
		return
	}
	quota := resource.UnlimitedQuota
	if raw := r.PostForm.Get("quota_gib"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 34)
		if err != nil || n <= 0 {
			renderInstallation(w, r, http.StatusBadRequest, "Enter a positive quota in GiB or leave it blank for unlimited storage.")
			return
		}
		quota = n << 30
	}
	err = i.Passwords.Do(ctx, func() error {
		return i.Tx.WithTx(ctx, func(ctx context.Context, q database.Querier) error {
			// This conflicts with all writers to users, including the operator CLI.
			// The database records completion through the insert trigger in this transaction.
			if _, err := q.ExecContext(ctx, `LOCK TABLE public.users IN SHARE ROW EXCLUSIVE MODE`); err != nil {
				return err
			}
			pending, err := InstallationPending(ctx, q)
			if err != nil {
				return err
			}
			if !pending {
				return apperr.NotFound("installation is complete")
			}
			svc := users.NewService(users.NewPostgresStore(q), 0)
			_, err = svc.Create(ctx, r.PostForm.Get("email"), r.PostForm.Get("password"), quota)
			return err
		})
	})
	if err == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	var appError *apperr.Error
	if errors.As(err, &appError) && appError.Status < 500 {
		renderInstallation(w, r, appError.Status, appError.Message)
		return
	}
	httpx.WriteError(w, r, err)
}

func renderInstallation(w http.ResponseWriter, r *http.Request, status int, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := installTmpl.Execute(w, struct{ Error string }{message}); err != nil {
		httpx.LoggerFrom(r.Context()).Error("write setup page", "error", err)
	}
}
