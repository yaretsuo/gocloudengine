// Package downloads owns bounded, process-local one-use native download tickets.
// Tickets survive neither restart nor routing to a different application instance.
package downloads

import (
	"container/heap"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

const maxTickets = 1024
const maxOwnerTickets = 8
const ticketTTL = time.Minute

type singleFiles interface {
	CheckDownload(context.Context, uuid.UUID, uuid.UUID) (int64, error)
	Download(http.ResponseWriter, *http.Request)
}

type authorization struct {
	ref     files.ContentRef
	owner   uuid.UUID
	expires time.Time
	check   func(context.Context) error
}

type ticket struct {
	archive *archiveSpec
	hash    [32]byte
	file    uuid.UUID
	auth    authorization
	expires time.Time
	index   int
}

type expiryQueue []*ticket

func (q expiryQueue) Len() int           { return len(q) }
func (q expiryQueue) Less(i, j int) bool { return q[i].expires.Before(q[j].expires) }
func (q expiryQueue) Swap(i, j int)      { q[i], q[j] = q[j], q[i]; q[i].index, q[j].index = i, j }
func (q *expiryQueue) Push(v any)        { t := v.(*ticket); t.index = len(*q); *q = append(*q, t) }
func (q *expiryQueue) Pop() any {
	n := len(*q) - 1
	t := (*q)[n]
	(*q)[n] = nil
	*q = (*q)[:n]
	return t
}

// Handler owns tickets; only hashes and non-bearer authorization snapshots are
// retained. All PostgreSQL checks finish before the existing streaming handler.
type Handler struct {
	mu     sync.Mutex
	items  map[[32]byte]*ticket
	owners map[uuid.UUID]int
	queue  expiryQueue
	now    func() time.Time
	grant  func(context.Context, string) (authorization, error)
	files  singleFiles
	archiveState
}

// NewHandler creates an independent bounded ticket store for this router.
func NewHandler(issuer *auth.TokenIssuer, files singleFiles) *Handler {
	h := &Handler{items: make(map[[32]byte]*ticket), owners: make(map[uuid.UUID]int), now: time.Now, files: files}
	h.grant = func(ctx context.Context, raw string) (authorization, error) {
		if issuer == nil {
			return authorization{}, auth.ErrInvalidToken
		}
		g, err := issuer.GrantDownload(ctx, raw)
		if err != nil {
			return authorization{}, err
		}
		return authorization{owner: g.Owner(), expires: g.Expires(), check: func(ctx context.Context) error {
			return issuer.ValidateDownload(ctx, g)
		}}, nil
	}
	return h
}

func (h *Handler) remove(t *ticket) {
	heap.Remove(&h.queue, t.index)
	delete(h.items, t.hash)
	if t.archive != nil {
		h.archiveCount--
		h.archiveOwners[t.auth.owner]--
		if h.archiveOwners[t.auth.owner] == 0 {
			delete(h.archiveOwners, t.auth.owner)
		}
	}
	h.owners[t.auth.owner]--
	if h.owners[t.auth.owner] == 0 {
		delete(h.owners, t.auth.owner)
	}
}

func (h *Handler) mint(ctx context.Context, file uuid.UUID, a authorization) (string, error) {
	return h.mintTicket(ctx, file, a, nil)
}

func (h *Handler) mintTicket(ctx context.Context, file uuid.UUID, a authorization, spec *archiveSpec) (string, error) {
	var bytes [32]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return "", err
	}
	raw := base64.RawURLEncoding.EncodeToString(bytes[:])
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	now := h.now()
	for len(h.queue) > 0 && !now.Before(h.queue[0].expires) {
		h.remove(h.queue[0])
	}
	if spec != nil {
		delete(h.preparing, a.owner)
	}
	if h.full(a.owner) || (spec != nil && h.archivesFull(a.owner)) {
		return "", apperr.New(http.StatusTooManyRequests, "download_busy", "download ticket limit reached; retry later")
	}
	expires := minTime(now.Add(ticketTTL), a.expires)
	if !now.Before(expires) {
		return "", apperr.Unauthorized("sign in again")
	}
	hash := sha256.Sum256([]byte(raw))
	if _, exists := h.items[hash]; exists {
		return "", apperr.Internal(nil)
	}
	if spec != nil {
		h.archiveCount++
		h.archiveOwners[a.owner]++
	}
	t := &ticket{archive: spec, hash: hash, file: file, auth: a, expires: expires}
	h.items[hash] = t
	h.owners[a.owner]++
	heap.Push(&h.queue, t)
	return raw, nil
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func (h *Handler) lookup(raw string, file uuid.UUID, consume bool) *ticket {
	return h.findTicket(raw, file, consume, false)
}

func (h *Handler) findTicket(raw string, file uuid.UUID, consume, archive bool) *ticket {
	if len(raw) != 43 {
		return nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(decoded) != 32 {
		return nil
	}
	hash := sha256.Sum256([]byte(raw))
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.items[hash]
	if t == nil || t.file != file || (t.archive != nil) != archive {
		return nil
	}
	if !h.now().Before(t.expires) {
		h.remove(t)
		return nil
	}
	if consume {
		h.remove(t)
	}
	return t
}

func privateResponse(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

// Issue authorizes one file and returns a short-lived native download URL.
func (h *Handler) Issue(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, apperr.NotFound("file not found"))
		return
	}
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		httpx.WriteError(w, r, apperr.Unauthorized("authentication required"))
		return
	}
	a, err := h.grant(ctx, parts[1])
	if err != nil {
		httpx.WriteError(w, r, apperr.Unauthorized("sign in again"))
		return
	}
	a.ref, err = files.RequestContent(r)
	if err == nil {
		a.ref.Generation, err = h.files.CheckDownload(files.WithContent(ctx, a.ref), a.owner, id)
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	raw, err := h.mint(ctx, id, a)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusCreated, map[string]string{"url": "/dl/" + id.String() + "/" + raw})
}

// Redeem consumes GET exactly once; HEAD does not consume, but revalidates auth.
func (h *Handler) Redeem(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, apperr.NotFound("download unavailable"))
		return
	}
	t := h.lookup(chi.URLParam(r, "ticket"), id, r.Method != http.MethodHead)
	if t == nil {
		httpx.WriteError(w, r, apperr.NotFound("download unavailable"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	err = t.auth.check(ctx)
	cancel()
	if err != nil {
		httpx.WriteError(w, r, apperr.NotFound("download unavailable"))
		return
	}
	h.files.Download(w, r.WithContext(httpx.WithUserID(files.WithContent(r.Context(), t.auth.ref), t.auth.owner)))
}
