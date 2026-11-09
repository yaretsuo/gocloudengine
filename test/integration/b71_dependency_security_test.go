//go:build integration

package integration

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"testing"

	archive "github.com/moby/go-archive"
	"github.com/stretchr/testify/require"
)

// CVE-2026-17106: lexical path checks miss a two-hop symlink escape. Exercise
// the patched dependency itself, in a disposable directory, not app storage.
// Advisory: https://github.com/moby/go-archive/security/advisories/GHSA-hfg8-hc9c-6c3h
func TestB71ArchiveExtractionStaysInsideRoot(t *testing.T) {
	root := t.TempDir()
	destination, victim := filepath.Join(root, "extract"), filepath.Join(root, "victim")
	require.NoError(t, os.MkdirAll(destination, 0o750))
	require.NoError(t, os.MkdirAll(victim, 0o750))
	var data bytes.Buffer
	writer := tar.NewWriter(&data)
	for _, header := range []*tar.Header{
		{Name: "safe.txt", Typeflag: tar.TypeReg, Mode: 0o640},
		{Name: "inner", Typeflag: tar.TypeDir, Mode: 0o750},
		{Name: "inner/go_up", Typeflag: tar.TypeSymlink, Linkname: ".."},
		{Name: "inner/go_up/escape", Typeflag: tar.TypeSymlink, Linkname: "../victim"},
		{Name: "inner/go_up/escape/newfile", Typeflag: tar.TypeReg, Mode: 0o640},
	} {
		require.NoError(t, writer.WriteHeader(header))
	}
	require.NoError(t, writer.Close())
	// Rejecting or skipping the malicious entry are both safe. An error alone
	// is not enough: vulnerable code can return an error after writing outside.
	_ = archive.Untar(bytes.NewReader(data.Bytes()), destination, &archive.TarOptions{NoLchown: true})
	require.FileExists(t, filepath.Join(destination, "safe.txt"))
	require.NoFileExists(t, filepath.Join(victim, "newfile"))
}
