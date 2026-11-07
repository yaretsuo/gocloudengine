package upload

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func testPolicy() Policy {
	return Policy{MaxUploadBytes: 1024, MinBytesPerSecond: 64 << 20, AllowedPauses: 800 * time.Millisecond, IdleTimeout: 300 * time.Millisecond,
		PublishMargin: 100 * time.Millisecond, FinalizeMargin: 100 * time.Millisecond, SafetyMargin: 100 * time.Millisecond, AdmissionTimeout: 200 * time.Millisecond, ResolutionTimeout: 100 * time.Millisecond}
}

func TestPolicyBudgetsAndOverflow(t *testing.T) {
	p := testPolicy()
	p.MaxUploadBytes = 1 << 30
	p.MinBytesPerSecond = 128 << 10
	p.AllowedPauses = 2 * time.Minute
	p.PublishMargin = 2 * time.Minute
	p.FinalizeMargin = 15 * time.Second
	p.SafetyMargin = time.Minute
	b, err := p.Budgets()
	require.NoError(t, err)
	require.Equal(t, 8539*time.Second, b.Operation)
	require.Equal(t, 152*time.Second, b.Parsing)
	for _, mutate := range []func(*Policy){func(p *Policy) { p.MinBytesPerSecond = 0 }, func(p *Policy) { p.MaxUploadBytes = math.MaxInt64 }, func(p *Policy) { p.MaxUploadBytes = math.MaxInt64 - multipartSlack; p.MinBytesPerSecond = 1 }, func(p *Policy) { p.SafetyMargin = time.Duration(math.MaxInt64) }, func(p *Policy) { p.IdleTimeout = 0 }, func(p *Policy) { p.AllowedPauses = -1 }} {
		p := testPolicy()
		mutate(&p)
		_, err := p.Budgets()
		require.Error(t, err)
	}
}

func TestPolicyEnvironmentIsOptInAndValidated(t *testing.T) {
	for key, value := range map[string]string{"MAX_UPLOAD_BYTES": "1048576", "UPLOAD_MIN_BYTES_PER_SECOND": "65536", "UPLOAD_ALLOWED_PAUSES": "2m", "UPLOAD_IDLE_TIMEOUT": "1m", "UPLOAD_PUBLISH_MARGIN": "2m", "UPLOAD_FINALIZE_MARGIN": "15s", "UPLOAD_SAFETY_MARGIN": "1m", "UPLOAD_ADMISSION_TIMEOUT": "10s", "UPLOAD_RESOLUTION_TIMEOUT": "5s"} {
		t.Setenv(key, value)
	}
	p, err := LoadPolicyFromEnv()
	require.NoError(t, err)
	require.Equal(t, int64(65536), p.MinBytesPerSecond)
	b, err := p.Budgets()
	require.NoError(t, err)
	require.Equal(t, 395*time.Second, b.Operation)
	t.Setenv("UPLOAD_IDLE_TIMEOUT", "unbounded")
	_, err = LoadPolicyFromEnv()
	require.Error(t, err)
}

func TestSupportedUploadSizeBoundaries(t *testing.T) {
	for _, n := range []int64{1, 1 << 30, MaxSupportedUploadBytes, 0, -1, MaxSupportedUploadBytes + 1, math.MaxInt64 - multipartSlack, math.MaxInt64} {
		p := testPolicy()
		p.MaxUploadBytes = n
		_, err := p.Budgets()
		if n > 0 && n <= MaxSupportedUploadBytes {
			require.NoError(t, err)
		} else {
			require.Error(t, err)
		}
	}
}
