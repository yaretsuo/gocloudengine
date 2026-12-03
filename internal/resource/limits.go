// Package resource holds process budgets. It never authorizes blob deletion.
package resource

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
)

type Limits struct {
	Uploads, UploadsPerUser                   int
	StagingBytes, MinFreeBytes, MinFreeInodes int64
	Files, Folders, Shares                    int64
	ArgonSlots, ArgonQueue                    int
}

// UnlimitedQuota is distinct from a limited quota of zero bytes.
const UnlimitedQuota int64 = -1

func Defaults() Limits {
	return Limits{Uploads: 8, UploadsPerUser: 2, MinFreeBytes: 1 << 30, MinFreeInodes: 1024,
		Files: 100000, Folders: 10000, Shares: 10000, ArgonSlots: 1, ArgonQueue: 8}
}

func (l Limits) Validate(maxUpload int64) error {
	if l.Uploads < 1 || l.Uploads > 10000 || l.UploadsPerUser < 1 || l.UploadsPerUser > l.Uploads ||
		maxUpload < 0 || l.StagingBytes < 0 || (l.StagingBytes > 0 && l.StagingBytes < maxUpload) ||
		l.MinFreeBytes < 0 || l.MinFreeBytes > math.MaxInt64-max(l.StagingBytes, maxUpload) ||
		l.MinFreeInodes < 0 || l.MinFreeInodes > math.MaxInt64-int64(l.Uploads)*8 ||
		l.Files < 1 || l.Folders < 1 || l.Shares < 1 || l.ArgonSlots < 1 || l.ArgonSlots > 16 || l.ArgonQueue < 0 || l.ArgonQueue > 1024 {
		return fmt.Errorf("invalid resource limits: check staging, disk reserves and concurrency")
	}
	return nil
}

var reasons = [...]string{"uploads_global", "uploads_user", "staging", "disk", "inodes", "files", "folders", "shares", "argon_queue", "quota"}
var refusals [len(reasons)]atomic.Uint64

func CountRejection(reason string) {
	for i, name := range reasons {
		if name == reason {
			refusals[i].Add(1)
			break
		}
	}
}

func Denied(reason string) error {
	CountRejection(reason)
	message := "resource limit reached; retry later"
	switch reason {
	case "staging":
		message = "upload staging capacity is reserved or the file exceeds its budget"
	case "disk":
		message = "not enough available disk space for the upload"
	case "inodes":
		message = "not enough filesystem inodes for the upload"
	case "uploads_global", "uploads_user":
		message = "too many active upload reservations; finish or cancel a transfer"
	}
	return apperr.New(http.StatusServiceUnavailable, "resource_"+reason, message)
}

func Metrics() map[string]float64 {
	v := make(map[string]float64, len(reasons))
	for i, name := range reasons {
		v["resource_rejected_"+name+"_total"] = float64(refusals[i].Load())
	}
	return v
}

type Capacity struct {
	Bytes, Inodes uint64
	InodesKnown   bool
}
type Probe func() (Capacity, error)

func representableCapacity(n uint64) int64 {
	if n > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(n)
}

// AdmitStorage is called while durable admissions are serialized. Charge full
// payloads, even as they materialize on disk, and allow for block rounding and
// directory entries in addition to the configured system reserves.
func (l Limits) AdmitStorage(probe Probe, active, owned, reserved, ownerBytes, requested int64) error {
	if active >= int64(l.Uploads) {
		return Denied("uploads_global")
	}
	if owned >= int64(l.UploadsPerUser) {
		return Denied("uploads_user")
	}
	if l.StagingBytes > 0 && (reserved > l.StagingBytes || requested > l.StagingBytes-reserved) {
		return Denied("staging")
	}
	c, err := probe()
	available := representableCapacity(c.Bytes)
	slack := (active + 1) * (64 << 10)
	if err != nil || available < l.MinFreeBytes || available-l.MinFreeBytes < slack {
		return Denied("disk")
	}
	if c.InodesKnown && representableCapacity(c.Inodes) < l.MinFreeInodes+(active+1)*8 {
		return Denied("inodes")
	}
	free := available - l.MinFreeBytes - slack
	if reserved > free || requested > free-reserved {
		return Denied("disk")
	}
	// Reserve some remaining headroom even on a single-account installation.
	global, perOwner := free-free/10, free-free/5
	if reserved > global || requested > global-reserved || ownerBytes > perOwner || requested > perOwner-ownerBytes {
		return Denied("staging")
	}
	return nil
}

// UploadBudget is shared by every writer in one application process. No clock
// or SQL expiry releases it: Release belongs to the actual returning writer.
type UploadBudget struct {
	mu     sync.Mutex
	limits Limits
	charge int64
	probe  Probe
	active int
	bytes  int64
	owners map[string]int
}

func NewUploadBudget(l Limits, maxUpload int64, probe Probe) (*UploadBudget, error) {
	if err := l.Validate(maxUpload); err != nil {
		return nil, err
	}
	if probe == nil {
		return nil, fmt.Errorf("storage capacity probe is required")
	}
	return &UploadBudget{limits: l, charge: maxUpload, probe: probe, owners: map[string]int{}}, nil
}

func (b *UploadBudget) Acquire(ctx context.Context, owner string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active >= b.limits.Uploads {
		return nil, Denied("uploads_global")
	}
	if b.owners[owner] >= b.limits.UploadsPerUser {
		return nil, Denied("uploads_user")
	}
	if b.limits.StagingBytes > 0 && b.charge > b.limits.StagingBytes-b.bytes {
		return nil, Denied("staging")
	}
	if b.charge > 0 {
		// Deployed processes use durable T1 reservations and use this budget
		// only for request slots. Keep byte admission for standalone callers.
		c, err := b.probe()
		free := representableCapacity(c.Bytes) - b.limits.MinFreeBytes
		if err != nil || free < b.bytes || b.charge > free-b.bytes {
			return nil, Denied("disk")
		}
		if c.InodesKnown && representableCapacity(c.Inodes) < b.limits.MinFreeInodes+int64(b.active+1)*8 {
			return nil, Denied("inodes")
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b.active++
	b.bytes += b.charge
	b.owners[owner]++
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.active--
			b.bytes -= b.charge
			b.owners[owner]--
			if b.owners[owner] == 0 {
				delete(b.owners, owner)
			}
		})
	}, nil
}

// CheckWrite is an additional observation against external disk users. OS free
// space probes cannot provide an atomic guarantee against other processes.
func (b *UploadBudget) CheckWrite() error {
	c, err := b.probe()
	if err != nil || representableCapacity(c.Bytes)-b.limits.MinFreeBytes < 65536 {
		return Denied("disk")
	}
	if c.InodesKnown && representableCapacity(c.Inodes) < b.limits.MinFreeInodes {
		return Denied("inodes")
	}
	return nil
}

func (b *UploadBudget) Snapshot() (int, int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.active, b.bytes
}
