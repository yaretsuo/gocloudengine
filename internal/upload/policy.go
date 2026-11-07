// Package upload implements journaled admission, streaming, finalization and
// resolution. The composition root activates it behind a rollout gate.
package upload

import (
	"fmt"
	"math"
	"math/big"
	"os"
	"strconv"
	"time"
)

const multipartSlack int64 = 4 << 20

// MaxSupportedUploadBytes bounds operator configuration, body-size arithmetic
// and reservation charges. Default remains 1 GiB; large uploads need staging.
const MaxSupportedUploadBytes int64 = 1 << 40 // 1 TiB

type Policy struct {
	MaxUploadBytes    int64
	MinBytesPerSecond int64
	AllowedPauses     time.Duration
	IdleTimeout       time.Duration
	PublishMargin     time.Duration
	FinalizeMargin    time.Duration
	SafetyMargin      time.Duration
	AdmissionTimeout  time.Duration
	ResolutionTimeout time.Duration
}

type Budgets struct{ Operation, Parsing, Request time.Duration }

func transferTime(bytes, rate int64) (time.Duration, error) {
	if bytes <= 0 || rate <= 0 {
		return 0, fmt.Errorf("upload size and minimum rate must be positive")
	}
	// Exact ceil(bytes * 1s / rate), without int64 multiplication overflow.
	n := new(big.Int).Mul(big.NewInt(bytes), big.NewInt(int64(time.Second)))
	n.Add(n, big.NewInt(rate-1)).Quo(n, big.NewInt(rate))
	if !n.IsInt64() {
		return 0, fmt.Errorf("upload transfer budget overflows duration")
	}
	return time.Duration(n.Int64()), nil
}

func durationSum(parts ...time.Duration) (time.Duration, error) {
	var result time.Duration
	for _, part := range parts {
		if part < 0 || result > time.Duration(math.MaxInt64)-part {
			return 0, fmt.Errorf("invalid upload duration budget")
		}
		result += part
	}
	return result, nil
}

func (p Policy) Budgets() (Budgets, error) {
	var b Budgets
	if p.MaxUploadBytes > MaxSupportedUploadBytes {
		return b, fmt.Errorf("MAX_UPLOAD_BYTES must be at most 1 TiB")
	}
	for _, d := range []time.Duration{p.IdleTimeout, p.PublishMargin, p.FinalizeMargin, p.SafetyMargin, p.AdmissionTimeout, p.ResolutionTimeout} {
		if d <= 0 {
			return b, fmt.Errorf("upload timeouts and margins must be positive")
		}
	}
	if p.AllowedPauses < 0 {
		return b, fmt.Errorf("upload pause allowance must not be negative")
	}
	transfer, err := transferTime(p.MaxUploadBytes, p.MinBytesPerSecond)
	if err != nil {
		return b, err
	}
	parse, err := transferTime(multipartSlack, p.MinBytesPerSecond)
	if err != nil {
		return b, err
	}
	// The same slack can follow the file part; reserve time to reach raw EOF.
	b.Operation, err = durationSum(transfer, parse, p.AllowedPauses, p.PublishMargin, p.FinalizeMargin, p.SafetyMargin)
	if err != nil {
		return b, err
	}
	if b.Operation < time.Microsecond {
		return b, fmt.Errorf("upload operation budget must fit PostgreSQL microsecond precision")
	}
	b.Parsing, err = durationSum(parse, p.AllowedPauses)
	if err != nil {
		return b, err
	}
	b.Request, err = durationSum(b.Parsing, p.AdmissionTimeout, b.Operation, p.ResolutionTimeout)
	return b, err
}

// LoadPolicyFromEnv is shared by the production config loader and test profiles.
// Defaults support 1 GiB at 128 KiB/s (~2h17m for bytes alone), not a short
// fixed upload timeout. Operators must validate these assumptions at ingress.
func LoadPolicyFromEnv() (Policy, error) {
	p := Policy{MaxUploadBytes: 1 << 30, MinBytesPerSecond: 128 << 10, AllowedPauses: 2 * time.Minute, IdleTimeout: time.Minute,
		PublishMargin: 2 * time.Minute, FinalizeMargin: 15 * time.Second, SafetyMargin: time.Minute, AdmissionTimeout: 10 * time.Second, ResolutionTimeout: 5 * time.Second}
	for key, dst := range map[string]*int64{"MAX_UPLOAD_BYTES": &p.MaxUploadBytes, "UPLOAD_MIN_BYTES_PER_SECOND": &p.MinBytesPerSecond} {
		if s, ok := os.LookupEnv(key); ok && s != "" {
			n, err := strconv.ParseInt(s, 10, 64)
			if err != nil {
				return p, fmt.Errorf("invalid %s: %w", key, err)
			}
			*dst = n
		}
	}
	for key, dst := range map[string]*time.Duration{"UPLOAD_ALLOWED_PAUSES": &p.AllowedPauses, "UPLOAD_IDLE_TIMEOUT": &p.IdleTimeout,
		"UPLOAD_PUBLISH_MARGIN": &p.PublishMargin, "UPLOAD_FINALIZE_MARGIN": &p.FinalizeMargin, "UPLOAD_SAFETY_MARGIN": &p.SafetyMargin,
		"UPLOAD_ADMISSION_TIMEOUT": &p.AdmissionTimeout, "UPLOAD_RESOLUTION_TIMEOUT": &p.ResolutionTimeout} {
		if s, ok := os.LookupEnv(key); ok && s != "" {
			d, err := time.ParseDuration(s)
			if err != nil {
				return p, fmt.Errorf("invalid %s: %w", key, err)
			}
			*dst = d
		}
	}
	_, err := p.Budgets()
	return p, err
}
