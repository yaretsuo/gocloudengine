package files

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestUploadRecheckSchedules(t *testing.T) {
	for i, want := range []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 6 * time.Hour, 24 * time.Hour, 24 * time.Hour} {
		require.Equal(t, want, UploadSuccessDelay(int64(i)))
	}
	for i, want := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute, time.Hour, time.Hour} {
		require.Equal(t, want, UploadErrorDelay(int64(i)))
	}
	require.Equal(t, 24*time.Hour, UploadSuccessDelay(math.MaxInt64))
	require.Equal(t, time.Hour, UploadErrorDelay(math.MaxInt64))
}

func TestConfiguredRechecksKeepDailyTailAndOwnSchedule(t *testing.T) {
	input := []time.Duration{2 * time.Minute, time.Hour, 24 * time.Hour}
	r, err := NewUploadOperations(nil).WithRecheckSchedule(input)
	require.NoError(t, err)
	input[0] = time.Nanosecond
	require.Equal(t, 2*time.Minute, r.successDelay(0))
	require.Equal(t, time.Hour, r.successDelay(1))
	require.Equal(t, 24*time.Hour, r.successDelay(math.MaxInt64))
	for _, bad := range [][]time.Duration{nil, {0, 24 * time.Hour}, {time.Nanosecond, 24 * time.Hour}, {time.Hour, time.Minute, 24 * time.Hour}, {time.Minute, time.Hour}, {48 * time.Hour}} {
		require.Error(t, ValidateUploadRechecks(bad))
	}
}
