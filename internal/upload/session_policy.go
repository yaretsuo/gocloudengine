package upload

import (
	"fmt"
	"time"
)

const maxChunkBytes int64 = 64 << 20

// SessionPolicy sets bounds for resumable admission and verification.
type SessionPolicy struct {
	ChunkBytes                           int64
	IdleTimeout, Lifetime, VerifyTimeout time.Duration
}

// DefaultSessionPolicy sets finite idle, lifetime and verification budgets.
func DefaultSessionPolicy() SessionPolicy {
	return SessionPolicy{ChunkBytes: 32 << 20, IdleTimeout: 24 * time.Hour, Lifetime: 7 * 24 * time.Hour, VerifyTimeout: 6 * time.Hour}
}

// Validate rejects sizes and lifetimes outside the supported ranges.
func (p SessionPolicy) Validate() error {
	if p.ChunkBytes < 1<<20 || p.ChunkBytes > maxChunkBytes {
		return fmt.Errorf("UPLOAD_CHUNK_BYTES must be between 1 MiB and 64 MiB")
	}
	if p.IdleTimeout < time.Minute || p.IdleTimeout > 48*time.Hour {
		return fmt.Errorf("UPLOAD_SESSION_IDLE_TIMEOUT must be between 1m and 48h")
	}
	if p.Lifetime < p.IdleTimeout || p.Lifetime > 30*24*time.Hour {
		return fmt.Errorf("UPLOAD_SESSION_MAX_AGE must cover the idle timeout and be at most 720h")
	}
	if p.VerifyTimeout < time.Second || p.VerifyTimeout > 24*time.Hour {
		return fmt.Errorf("UPLOAD_SESSION_VERIFY_TIMEOUT must be between 1s and 24h")
	}
	return nil
}

func (p Policy) partBudgets(bytes int64) (data, request time.Duration, err error) {
	transfer, err := transferTime(bytes, p.MinBytesPerSecond)
	if err != nil {
		return 0, 0, err
	}
	data, err = durationSum(transfer, p.AllowedPauses)
	if err != nil {
		return 0, 0, err
	}
	request, err = durationSum(p.AdmissionTimeout, data, p.PublishMargin, p.ResolutionTimeout)
	return data, request, err
}

// PartRequestBudget includes the largest possible existing session chunk.
func (p Policy) PartRequestBudget() (time.Duration, error) {
	_, request, err := p.partBudgets(maxChunkBytes)
	return request, err
}
