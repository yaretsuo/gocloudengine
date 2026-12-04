package deployment

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUnpackRC1Storage(t *testing.T) {
	dir := t.TempDir()
	data := unpackFixture(t, []tar.Header{
		{Name: "./", Typeflag: tar.TypeDir},
		{Name: "./objects/", Typeflag: tar.TypeDir},
		{Name: "./objects/blob", Typeflag: tar.TypeReg, Size: 1},
		{Name: "./objects/staging-link", Typeflag: tar.TypeLink, Linkname: "./objects/blob"},
		{Name: "./.keep", Typeflag: tar.TypeReg},
	})
	require.NoError(t, Unpack(data, dir, false))
	blob, err := os.Stat(filepath.Join(dir, "objects", "blob"))
	require.NoError(t, err)
	link, err := os.Stat(filepath.Join(dir, "objects", "staging-link"))
	require.NoError(t, err)
	require.True(t, os.SameFile(blob, link))
}

func TestUnpackRejectsUnexpectedStorageEntry(t *testing.T) {
	dir := t.TempDir()
	data := unpackFixture(t, []tar.Header{
		{Name: "objects/", Typeflag: tar.TypeDir},
		{Name: "objects/../escape", Typeflag: tar.TypeReg},
	})
	require.ErrorContains(t, Unpack(data, dir, false), "unexpected storage archive path")
	require.NoFileExists(t, filepath.Join(dir, "escape"))
}

func unpackFixture(t *testing.T, headers []tar.Header) *bytes.Reader {
	t.Helper()
	var data bytes.Buffer
	writer := tar.NewWriter(&data)
	for _, header := range headers {
		require.NoError(t, writer.WriteHeader(&header))
		_, err := writer.Write(make([]byte, header.Size))
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())
	return bytes.NewReader(data.Bytes())
}
