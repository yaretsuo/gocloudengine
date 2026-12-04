package shares

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUnavailableShareContentNegotiation(t *testing.T) {
	for accept, want := range map[string]bool{
		"":                 false,
		"*/*":              false,
		"application/json": false,
		"text/html,application/xhtml+xml,*/*;q=0.8": true,
		"text/html;q=0,*/*":                         false,
		"text/html;q=invalid":                       false,
		"text/html;q=0.9,application/json":          false,
		"text/html,application/json;q=0.9":          true,
	} {
		req := httptest.NewRequest(http.MethodGet, "/s/token", nil)
		req.Header.Set("Accept", accept)
		require.Equal(t, want, acceptsSharePage(req), accept)
	}
}

func TestPublicDownloadKeepsAttachmentClients(t *testing.T) {
	for _, tt := range []struct {
		name, method, accept, mode, byteRange, query string
		page                                         bool
	}{
		{name: "browser navigation", method: http.MethodGet, accept: "text/html", mode: "navigate", page: true},
		{name: "direct HTTP client", method: http.MethodGet, accept: "text/html"},
		{name: "browser fetch", method: http.MethodGet, accept: "text/html", mode: "same-origin"},
		{name: "download action", method: http.MethodGet, accept: "text/html", mode: "navigate", query: "?download=1"},
		{name: "range", method: http.MethodGet, accept: "text/html", mode: "navigate", byteRange: "bytes=0-1"},
		{name: "head", method: http.MethodHead, accept: "text/html", mode: "navigate"},
		{name: "prefers JSON", method: http.MethodGet, accept: "application/json, text/html;q=0.5", mode: "navigate"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, "/s/token"+tt.query, nil)
			req.Header.Set("Accept", tt.accept)
			req.Header.Set("Sec-Fetch-Mode", tt.mode)
			req.Header.Set("Range", tt.byteRange)
			require.Equal(t, tt.page, showDownloadPage(req))
		})
	}
}
