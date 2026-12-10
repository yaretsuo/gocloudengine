package administration

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/diagnostics"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

type runtimeSampleView struct {
	SeriesID   string `json:"series_id"`
	SampleUsec int64  `json:"sample_usec,string"`
	diagnostics.RuntimeCgroup
}

func runtimeSampleHTTP() http.HandlerFunc {
	origin, processKey := time.Now(), uuid.NewString()
	return func(w http.ResponseWriter, _ *http.Request) {
		data, source := diagnostics.SampleRuntimeCgroup()
		series := sha256.Sum256([]byte(processKey + ":" + source))
		httpx.JSON(w, http.StatusOK, runtimeSampleView{
			SeriesID: hex.EncodeToString(series[:16]), SampleUsec: time.Since(origin).Microseconds(),
			RuntimeCgroup: data,
		})
	}
}
