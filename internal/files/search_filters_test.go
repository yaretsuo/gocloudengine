package files

import (
	"encoding/base64"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestSearchCursorScope(t *testing.T) {
	owner := uuid.New()
	key := strings.Repeat("k", 32)
	service := func() *Service { return NewService(nil, nil, nil, 0, nil) }
	first := service().WithSearchSecret(key)
	second := service().WithSearchSecret(key)
	parse := func(q string) searchFilters {
		values, err := url.ParseQuery(q)
		require.NoError(t, err)
		f, err := parseSearch(values)
		require.NoError(t, err)
		return f
	}
	f := parse("sort=name&q=+Cafe%CC%81+&max_size=01&created_from=2026-03-08T00:00:00-05:00")
	equivalent := parse("sort=name&direction=desc&q=Caf%C3%A9&max_size=1&created_from=2026-03-08T05:00:00Z")
	last := SearchResult{ID: uuid.New(), Kind: "file", Name: strings.Repeat("<", 255)}
	token := first.searchCursor(owner, f, last)
	pos, err := second.searchAfter(owner, equivalent, token)
	require.NoError(t, err)
	require.Equal(t, last.Name, pos.Name)
	require.Equal(t, last.ID, pos.ID)

	_, err = service().WithSearchSecret(strings.Repeat("x", 32)).searchAfter(owner, f, token)
	require.Error(t, err)
	_, err = second.searchAfter(uuid.New(), f, token)
	require.Error(t, err)
	raw, err := base64.RawURLEncoding.DecodeString(token)
	require.NoError(t, err)
	for _, index := range []int{8, len(raw) - 1} {
		raw[index] ^= 1
		_, err = second.searchAfter(owner, f, base64.RawURLEncoding.EncodeToString(raw))
		require.Error(t, err)
		raw[index] ^= 1
	}
	unsigned := objectCursor{at: time.Now(), id: last.ID, kind: last.Kind}.encode()
	_, err = second.searchAfter(owner, f, unsigned)
	require.Error(t, err)
}

func TestSearchBindsLiteralPattern(t *testing.T) {
	const input = `100%_\' OR TRUE --`
	f, err := parseSearch(url.Values{"q": {input}})
	require.NoError(t, err)
	query, args := searchQuery(uuid.New(), f, nil, 51)
	require.NotContains(t, query, input)
	require.Contains(t, args, `%100\%\_\\' OR TRUE --%`)
	require.NotContains(t, query, "OFFSET")
}
