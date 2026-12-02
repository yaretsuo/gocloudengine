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
