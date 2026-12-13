package downloads

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

const (
	archiveName       = "GoCloudEngine.zip"
	metadataBudget    = 10 * time.Second
	maxArchiveTickets = 16
	maxOwnerArchives  = 2
	maxPreparations   = 2
)

// One process-wide slot includes snapshot acquisition, COMMIT, streaming,
// abort and reader closure. Never wait for capacity under the owner lock.
var streaming atomic.Bool

type archiveState struct {
	tx      database.Transactor
	storage storage.Storage
	// Protected by Handler.mu together with the existing ticket queue.
	archiveCount  int
	archiveOwners map[uuid.UUID]int
	preparing     map[uuid.UUID]*archiveSpec
}

// EnableArchives attaches the same primary and local store before routing starts.
func (h *Handler) EnableArchives(db *sql.DB, store storage.Storage) {
	if db == nil || store == nil {
		return
	}
	h.archiveState = archiveState{
		tx: database.NewTransactor(db), storage: store,
		archiveOwners: make(map[uuid.UUID]int), preparing: make(map[uuid.UUID]*archiveSpec),
	}
}

func (h *Handler) full(owner uuid.UUID) bool {
	count := h.owners[owner]
	if h.preparing[owner] != nil {
		count++
	}
	return len(h.items)+len(h.preparing) >= maxTickets || count >= maxOwnerTickets
}

func (h *Handler) archivesFull(owner uuid.UUID) bool {
	count := h.archiveOwners[owner]
	if h.preparing[owner] != nil {
		count++
	}
	return h.archiveCount+len(h.preparing) >= maxArchiveTickets || count >= maxOwnerArchives
}

func (h *Handler) reserve(owner uuid.UUID, spec *archiveSpec) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	for len(h.queue) > 0 && !now.Before(h.queue[0].expires) {
		h.remove(h.queue[0])
	}
	if h.tx == nil || len(h.preparing) >= maxPreparations || h.preparing[owner] != nil || h.full(owner) || h.archivesFull(owner) {
		return false
	}
	h.preparing[owner] = spec
	return true
}

func (h *Handler) releasePreparation(owner uuid.UUID, spec *archiveSpec) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.preparing[owner] == spec {
		delete(h.preparing, owner)
	}
}

// DecodeJSON enforces framing and the read deadline. A token pass over
// the bounded object also rejects duplicate keys and case aliases that
// encoding/json would otherwise silently merge into the selection.
func readRoots(w http.ResponseWriter, r *http.Request) ([]root, error) {
	var raw json.RawMessage
	if err := httpx.DecodeJSON(w, r, &raw, 16384); err != nil {
		return nil, err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	take := func(expected any) bool { v, err := d.Token(); return err == nil && v == expected }
	invalid := apperr.Validation("invalid or duplicate archive item")
	if !take(json.Delim('{')) || !take("items") || !take(json.Delim('[')) {
		return nil, invalid
	}
	seen := map[uuid.UUID]bool{}
	var roots []root
	for d.More() {
		if len(roots) >= maxRoots {
			return nil, limitError()
		}
		if !take(json.Delim('{')) {
			return nil, invalid
		}
		var kind, value string
		for range 2 {
			key, err := d.Token()
			if err != nil {
				return nil, invalid
			}
			switch key {
			case "id":
				err = d.Decode(&value)
			case "kind":
				err = d.Decode(&kind)
			default:
				return nil, invalid
			}
			if err != nil {
				return nil, invalid
			}
		}
		id, err := uuid.Parse(value)
		if !take(json.Delim('}')) || err != nil || id == uuid.Nil || !strings.EqualFold(id.String(), value) || seen[id] || (kind != "file" && kind != "folder") {
			return nil, invalid
		}
		seen[id] = true
		roots = append(roots, root{kind, id})
	}
	if !take(json.Delim(']')) || !take(json.Delim('}')) || len(roots) == 0 {
		return nil, invalid
	}
	return roots, nil
}

func archiveError(w http.ResponseWriter, r *http.Request, err error) {
	// Never pass driver or filesystem errors through to the request logger.
	var app *apperr.Error
	switch {
	case errors.As(err, &app):
		err = apperr.New(app.Status, app.Code, app.Message)
	case errors.Is(err, context.DeadlineExceeded):
		err = context.DeadlineExceeded
	case errors.Is(err, context.Canceled):
		err = context.Canceled
	default:
		err = apperr.New(500, "archive_failed", "Cannot prepare archive.")
	}
	httpx.WriteError(w, r, err)
}

// IssueArchive prepares a manifest and issues a single-use download ticket.
func (h *Handler) IssueArchive(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	roots, err := readRoots(w, r)
	if err != nil {
		archiveError(w, r, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), metadataBudget)
	defer cancel()
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		archiveError(w, r, apperr.Unauthorized("sign in again"))
		return
	}
	a, err := h.grant(ctx, parts[1])
	if err != nil {
		archiveError(w, r, apperr.Unauthorized("sign in again"))
		return
	}
	spec := &archiveSpec{roots: roots}
	if !h.reserve(a.owner, spec) {
		archiveError(w, r, apperr.New(429, "download_busy", "Archive preparation or ticket limit reached. Retry later."))
		return
	}
	defer h.releasePreparation(a.owner, spec)
	m, err := h.snapshot(ctx, a.owner, spec, false)
	if err != nil {
		archiveError(w, r, err)
		return
	}
	raw, err := h.mintTicket(ctx, uuid.Nil, a, spec)
	if err != nil {
		archiveError(w, r, err)
		return
	}
	httpx.JSON(w, 201, map[string]any{"url": "/dl/archives/" + raw, "filename": archiveName, "entry_count": len(m.entries), "size_exact": strconv.FormatInt(m.size, 10)})
}

// RedeemArchive revalidates the ticket and streams the matching ZIP snapshot.
func (h *Handler) RedeemArchive(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	w.Header().Set("Accept-Ranges", "none")
	// No request body belongs to a native download. In particular, do not
	// let an HTTP/1 response implicitly drain a slow body with readers open.
	if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		if r.ProtoMajor == 1 {
			r.Close = true
			w.Header().Set("Connection", "close")
			_ = http.NewResponseController(w).SetReadDeadline(time.Now())
		}
		archiveError(w, r, apperr.Validation("archive download does not accept a request body"))
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		archiveError(w, r, apperr.New(405, "archive_method", "Use GET for archive downloads."))
		return
	}
	if r.Header.Values("Range") != nil {
		archiveError(w, r, apperr.New(416, "archive_range", "Archive ranges are not supported."))
		return
	}
	raw := chi.URLParam(r, "ticket")
	unavailable := apperr.NotFound("archive download unavailable")
	// Probe first so random URLs cannot monopolize the slot. A busy response
	// leaves the ticket intact. Exactly one GET can consume it after admission.
	if h.findTicket(raw, uuid.Nil, false, true) == nil {
		archiveError(w, r, unavailable)
		return
	}
	if !streaming.CompareAndSwap(false, true) {
		archiveError(w, r, archiveBusy())
		return
	}
	defer streaming.Store(false)
	if !archiveFDHeadroom() {
		archiveError(w, r, archiveBusy())
		return
	}
	t := h.findTicket(raw, uuid.Nil, true, true)
	if t == nil {
		archiveError(w, r, unavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), metadataBudget)
	defer cancel()
	if t.auth.check(ctx) != nil {
		archiveError(w, r, unavailable)
		return
	}
	m, err := h.snapshot(ctx, t.auth.owner, t.archive, true)
	if err != nil {
		archiveError(w, r, err)
		return
	}
	defer m.close()
	if ctx.Err() != nil {
		archiveError(w, r, ctx.Err())
		return
	}
	if !h.now().Before(t.expires) {
		archiveError(w, r, unavailable)
		return
	}
	cancel()
	serveArchive(w, r, m)
}

func archiveBusy() error {
	return apperr.New(503, "archive_busy", "Archive download capacity is busy. Retry later.")
}
