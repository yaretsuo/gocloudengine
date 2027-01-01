// Package media authorizes native media reads without exposing credentials in URLs.
package media

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

const (
	lifetime     = 60 * time.Second
	maxGrants    = 256
	ownerGrants  = 8
	maxStreams   = 32
	ownerStreams = 4
)

type source interface {
	Get(context.Context, uuid.UUID, uuid.UUID) (files.File, error)
	Download(context.Context, uuid.UUID, uuid.UUID) (files.Download, error)
}

type identity struct {
	file              uuid.UUID
	size              int64
	key, digest, mime string
}

func identify(f files.File) (identity, bool) {
	kind, _, err := mime.ParseMediaType(f.MIME)
	if err != nil || len(f.SHA256) != 32 || f.Size <= 0 || f.DeletedAt != nil {
		return identity{}, false
	}
	switch kind {
	case "video/mp4", "video/webm", "video/ogg", "video/quicktime",
		"audio/mp4", "audio/webm", "audio/ogg", "application/ogg", "audio/mpeg", "audio/flac", "audio/aac", "audio/wav", "audio/wave", "audio/x-wav":
	default:
		return identity{}, false
	}
	return identity{f.ID, f.Size, f.StorageKey, hex.EncodeToString(f.SHA256), kind}, true
}

type grant struct {
	id      uuid.UUID
	ref     files.ContentRef
	session httpx.SessionIdentity
	content identity
	expires time.Time // protected by Handler.mu
}

// Handler manages session-bound grants and concurrent native media streams.
type Handler struct {
	files   source
	check   func(context.Context, httpx.SessionIdentity) error
	secure  bool
	key     [32]byte
	now     func() time.Time
	mu      sync.Mutex
	grants  map[uuid.UUID]*grant
	streams int
	owners  map[uuid.UUID]int
}

// New creates a media handler with a process-local binding key.
func New(db *sql.DB, files source, secure bool) *Handler {
	h := &Handler{files: files, secure: secure, now: time.Now, grants: make(map[uuid.UUID]*grant), owners: make(map[uuid.UUID]int)}
	rand.Read(h.key[:])
	h.check = func(ctx context.Context, s httpx.SessionIdentity) error {
		_, err := auth.CheckSession(ctx, db, s)
		return err
	}
	return h
}

// One browser binding per authenticated family, shared by concurrent tabs.
// The process-local key and grant table both disappear on restart.
func (h *Handler) binding(s httpx.SessionIdentity) string {
	mac := hmac.New(sha256.New, h.key[:])
	mac.Write(s.UserID[:])
	mac.Write(s.FamilyID[:])
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (h *Handler) respond(w http.ResponseWriter, r *http.Request, g *grant) {
	httpx.SetMediaBinding(w, r, h.binding(g.session), int(lifetime.Seconds()), h.secure)
	httpx.JSON(w, http.StatusOK, map[string]any{"id": g.id, "ttl": int(lifetime.Seconds())})
}

// Issue creates a playback grant for the requested content.
func (h *Handler) Issue(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	s, ok := httpx.SessionFrom(r.Context())
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if !ok || s.FamilyID == uuid.Nil || err != nil {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	ref, err := files.RequestContent(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	f, err := h.files.Get(files.WithContent(ctx, ref), s.UserID, id)
	content, allowed := identify(f)
	if err != nil || !allowed || f.OwnerID != s.UserID || content.file != id || content.digest != r.Header.Get("X-Content-SHA256") {
		http.NotFound(w, r)
		return
	}
	ref.Generation = f.Generation
	g := &grant{ref: ref, id: uuid.New(), session: s, content: content}
	h.mu.Lock()
	now := h.now()
	count := 0
	for key, item := range h.grants {
		if !now.Before(item.expires) {
			delete(h.grants, key)
		} else if item.session.UserID == s.UserID {
			count++
		}
	}
	if len(h.grants) >= maxGrants || count >= ownerGrants || ctx.Err() != nil {
		h.mu.Unlock()
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	g.expires = now.Add(lifetime)
	h.grants[g.id] = g
	h.mu.Unlock()
	h.respond(w, r, g)
}

func (h *Handler) live(g *grant) bool {
	return h.grants[g.id] == g && h.now().Before(g.expires)
}

func (h *Handler) lookup(r *http.Request) *grant {
	id, err := uuid.Parse(chi.URLParam(r, "grant"))
	cookies := r.CookiesNamed(httpx.MediaCookieName)
	if err != nil || len(cookies) != 1 {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	g := h.grants[id]
	if g == nil || !h.live(g) || !hmac.Equal([]byte(cookies[0].Value), []byte(h.binding(g.session))) {
		return nil
	}
	return g
}

func (h *Handler) valid(ctx context.Context, g *grant) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if h.check(ctx, g.session) != nil {
		return false
	}
	f, err := h.files.Get(files.WithContent(ctx, g.ref), g.session.UserID, g.content.file)
	current, ok := identify(f)
	return err == nil && ok && f.OwnerID == g.session.UserID && current == g.content
}

// Renew extends a live grant after rechecking the session and content identity.
func (h *Handler) Renew(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	g := h.lookup(r)
	s, ok := httpx.SessionFrom(r.Context())
	if !ok || g == nil || g.session.UserID != s.UserID || g.session.FamilyID != s.FamilyID || !h.valid(r.Context(), g) {
		http.NotFound(w, r)
		return
	}
	h.mu.Lock()
	if !h.live(g) {
		h.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	g.expires = h.now().Add(lifetime)
	h.mu.Unlock()
	h.respond(w, r, g)
}

// Revoke invalidates a grant on a bound browser's explicit teardown request.
func (h *Handler) Revoke(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	// Cookie-bound teardown also works during pagehide and session replacement.
	if g := h.lookup(r); g != nil && r.Header.Get("X-Media-Revoke") == "1" {
		h.mu.Lock()
		delete(h.grants, g.id)
		h.mu.Unlock()
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) acquire(g *grant) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	owner := g.session.UserID
	if !h.live(g) || h.streams >= maxStreams || h.owners[owner] >= ownerStreams {
		return false
	}
	h.streams++
	h.owners[owner]++
	return true
}

func (h *Handler) release(owner uuid.UUID) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.streams--
	h.owners[owner]--
	if h.owners[owner] == 0 {
		delete(h.owners, owner)
	}
}

// ServeContent reads through this wrapper, including after a seek. Stop on
// local revocation or expiry and periodically revalidate long-lived streams.
type stream struct {
	io.ReadSeeker
	h    *Handler
	g    *grant
	ctx  context.Context
	next time.Time
}

func (s *stream) Read(p []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	if !s.h.now().Before(s.next) {
		if !s.h.valid(s.ctx, s.g) {
			return 0, io.ErrClosedPipe
		}
		s.next = s.h.now().Add(5 * time.Second)
	}
	s.h.mu.Lock()
	ok := s.h.live(s.g)
	s.h.mu.Unlock()
	if !ok {
		return 0, io.ErrClosedPipe
	}
	return s.ReadSeeker.Read(p[:min(len(p), 32<<10)])
}

// Native players need only one range. Reject malformed or conditional ranges
// before ServeContent can fall back to a full response.
func validRange(r *http.Request) bool {
	values := r.Header.Values("Range")
	if len(values) == 0 {
		return true
	}
	if len(values) != 1 || r.Header.Get("If-Range") != "" {
		return false
	}
	value, ok := strings.CutPrefix(values[0], "bytes=")
	start, end, found := strings.Cut(value, "-")
	if !ok || !found || start == "" && end == "" {
		return false
	}
	if start != "" {
		if _, err := strconv.ParseUint(start, 10, 63); err != nil {
			return false
		}
	}
	if end != "" {
		n, err := strconv.ParseUint(end, 10, 63)
		if err != nil || start == "" && n == 0 {
			return false
		}
	}
	return true
}

// Serve streams the authorized content or a single byte range.
func (h *Handler) Serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	site := r.Header.Get("Sec-Fetch-Site")
	g := h.lookup(r)
	switch r.Header.Get("Sec-Fetch-Dest") {
	case "", "audio", "video", "empty":
	default:
		http.NotFound(w, r)
		return
	}
	if g == nil || r.Header.Get("Authorization") != "" || site != "" && site != "same-origin" {
		http.NotFound(w, r)
		return
	}
	if !h.acquire(g) {
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	defer h.release(g.session.UserID)
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if h.check(ctx, g.session) != nil {
		http.NotFound(w, r)
		return
	}
	d, err := h.files.Download(files.WithContent(ctx, g.ref), g.session.UserID, g.content.file)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer func() { _ = d.Body.Close() }()
	cancel()
	current, ok := identify(d.File)
	h.mu.Lock()
	live := h.live(g)
	h.mu.Unlock()
	if !live || !ok || d.File.OwnerID != g.session.UserID || current != g.content {
		http.NotFound(w, r)
		return
	}
	if !validRange(r) {
		w.Header().Set("Content-Range", "bytes */"+strconv.FormatInt(current.size, 10))
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	w.Header().Set("Content-Type", current.mime)
	w.Header().Set("X-Content-SHA256", current.digest)
	body := &stream{d.Body, h, g, r.Context(), h.now().Add(5 * time.Second)}
	httpx.ServeDownload(w, r, "", time.Time{}, body)
}
