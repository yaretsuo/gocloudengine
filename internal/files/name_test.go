package files

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSanitizeNameAccepts(t *testing.T) {
	valid := []string{
		"report.pdf",
		"café.txt",
		"a b.txt",
		"名前.txt",
		"file (1) [final].tar.gz",
		strings.Repeat("x", maxNameRunes),
	}
	for _, name := range valid {
		t.Run(name, func(t *testing.T) {
			got, err := SanitizeName(name)
			require.NoError(t, err)
			require.NotEmpty(t, got)
		})
	}
}

func TestSanitizeNameRejects(t *testing.T) {
	invalid := []string{
		"",
		"   ",
		".",
		"..",
		"a/b.txt",
		`a\b.txt`,
		"a\x00b.txt",
		"line\nbreak.txt",
		"bell\x07.txt",
		"bidi\u202Etxt.exe",
		"isolate\u2066.txt",
		"trailing.",
		strings.Repeat("x", maxNameRunes+1),
		string([]byte{0xff, 0xfe}),
	}
	for _, name := range invalid {
		t.Run(name, func(t *testing.T) {
			_, err := SanitizeName(name)
			require.Error(t, err)
		})
	}
}
