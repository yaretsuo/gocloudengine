package httpx

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func FuzzDecodeJSON(f *testing.F) {
	for _, seed := range []string{`{"name":"ok"}`, `{"unknown":1}`, `{}`, `{} {}`, `{"name":`, strings.Repeat("x", 2049)} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, body string) {
		if len(body) > 8192 {
			return
		}
		var dst struct {
			Name string `json:"name"`
		}
		request := httptest.NewRequest("POST", "/", strings.NewReader(body))
		defer func() { _ = request.Body.Close() }()
		err := DecodeJSON(httptest.NewRecorder(), request, &dst, 2048)
		if err == nil && len(body) > 2048 {
			t.Fatal("accepted oversized JSON")
		}
	})
}
