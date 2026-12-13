package downloads

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/database"
)

func TestArchiveNamesAndFingerprint(t *testing.T) {
	for _, s := range []string{"", "..", ".", "./a", "//server", "C:evil", `a\b`, "a\x00b", "a\x7f", "a\nb", "x:stream", "nul.txt", "PRN .jpg", "com¹", "AUX", "Lpt9.", "LPT2.png", "conout$", "a ", "a.", "x*", "?", "a|b", "a\"b", "<>"} {
		require.False(t, validComponent(s), s)
	}
	for _, s := range []string{"x.tar.gz", "COM10", "資料", "Résumé", "a.b", "..test"} {
		require.True(t, validComponent(s), s)
	}
	a := root{"file", uuid.MustParse("00000000-0000-0000-0000-000000000001")}
	b := root{"file", uuid.MustParse("00000000-0000-0000-0000-000000000002")}
	c := root{"folder", uuid.New()}
	nodes := map[root]node{a: {root: a, Name: "É.txt", Key: "a", Digest: make([]byte, 32)}, b: {root: b, Name: "e\u0301.TXT", Key: "b", Digest: make([]byte, 32)}, c: {root: c, Name: "É.txt"}}
	m, hash, err := makeManifest(nodes)
	require.NoError(t, err)
	require.Equal(t, "É.txt", m.entries[0].Path)
	require.Equal(t, "e\u0301 (2).TXT", m.entries[1].Path)
	require.Equal(t, "É.txt (2)/", m.entries[2].Path)
	_, repeat, err := makeManifest(nodes)
	require.NoError(t, err)
	require.Equal(t, hash, repeat)
	n := nodes[b]
	n.Key = "changed"
	nodes[b] = n
	_, changed, err := makeManifest(nodes)
	require.NoError(t, err)
	require.NotEqual(t, hash, changed)
	for _, key := range []root{a, b} {
		n := nodes[key]
		n.Parent = uuid.NullUUID{UUID: c.ID, Valid: true}
		nodes[key] = n
	}
	_, _, err = makeManifest(nodes)
	require.Error(t, err)
	n = nodes[c]
	n.Parent = uuid.NullUUID{UUID: c.ID, Valid: true}
	_, _, err = makeManifest(map[root]node{c: n})
	require.Error(t, err)
}

func TestArchiveBounds(t *testing.T) {
	nodes := map[root]node{}
	for i := range maxFiles {
		key := root{"file", uuid.New()}
		nodes[key] = node{root: key, Name: fmt.Sprint(i), Digest: make([]byte, 32), Size: maxBytes / maxFiles}
	}
	m, _, err := makeManifest(nodes)
	require.NoError(t, err)
	require.EqualValues(t, maxBytes, m.size)
	key := root{"file", uuid.New()}
	nodes[key] = node{root: key, Name: "zero", Digest: make([]byte, 32)}
	_, _, err = makeManifest(nodes)
	require.Error(t, err)
	nodes = map[root]node{}
	var parent uuid.NullUUID
	for i := range 5 {
		dir := root{"folder", uuid.New()}
		nodes[dir] = node{root: dir, Parent: parent, Name: strings.Repeat("名", 80)}
		_, _, err = makeManifest(nodes)
		if i == 4 {
			require.Error(t, err)
		} else {
			require.NoError(t, err)
		}
		parent = uuid.NullUUID{UUID: dir.ID, Valid: true}
	}
	for _, raw := range []string{
		`{"items":[],"items":[{"kind":"file","id":"00000000-0000-0000-0000-000000000001"}]}`,
		`{"items":[{"kind":"folder","kind":"file","id":"00000000-0000-0000-0000-000000000001"}]}`,
		`{"items":[]}`, `{"items":[{"kind":"file","id":"bad"}]}`, `{"items":[{"kind":"folder","id":"00000000-0000-0000-0000-000000000001","extra":0}]}`, `{"items":[` + strings.Repeat("{},", 100) + `{}]}`, strings.Repeat(" ", 16385) + "{}"} {
		_, err := readRoots(httptest.NewRecorder(), httptest.NewRequest("POST", "/", strings.NewReader(raw)))
		require.Error(t, err)
	}
}

func TestArchiveTicketLimitsAndAtomicRedeem(t *testing.T) {
	h, f, _, _ := testHandler(t)
	h.archiveState = archiveState{tx: database.NewTransactor(nil), archiveOwners: map[uuid.UUID]int{}, preparing: map[uuid.UUID]*archiveSpec{}}
	now := h.now()
	a := authorization{owner: f.owner, expires: now.Add(time.Hour)}
	first, second := &archiveSpec{}, &archiveSpec{}
	other := uuid.New()
	require.True(t, h.reserve(a.owner, first))
	require.False(t, h.reserve(a.owner, second))
	require.True(t, h.reserve(other, second))
	require.False(t, h.reserve(uuid.New(), &archiveSpec{}))
	h.releasePreparation(other, second)
	raw, err := h.mintTicket(t.Context(), uuid.Nil, a, first)
	require.NoError(t, err)
	require.Nil(t, h.lookup(raw, uuid.Nil, true))
	require.True(t, h.reserve(a.owner, second))
	for range maxOwnerTickets - 2 {
		_, err = h.mint(t.Context(), f.id, a)
		require.NoError(t, err)
	}
	_, err = h.mint(t.Context(), f.id, a)
	require.Error(t, err)
	_, err = h.mintTicket(t.Context(), uuid.Nil, a, second)
	require.NoError(t, err)
	require.False(t, h.reserve(a.owner, &archiveSpec{}))
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 24 {
		wg.Go(func() {
			if h.findTicket(raw, uuid.Nil, true, true) != nil {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	require.EqualValues(t, 1, wins.Load())
	for range 15 {
		a.owner = uuid.New()
		spec := &archiveSpec{}
		require.True(t, h.reserve(a.owner, spec))
		raw, err = h.mintTicket(t.Context(), uuid.Nil, a, spec)
		require.NoError(t, err)
	}
	require.False(t, h.reserve(uuid.New(), &archiveSpec{}))
	h.now = func() time.Time { return now.Add(time.Minute) }
	require.Nil(t, h.findTicket(raw, uuid.Nil, true, true))
	require.True(t, h.reserve(a.owner, first))
	require.Zero(t, h.archiveCount)
	a.expires = h.now().Add(time.Second)
	raw, err = h.mintTicket(t.Context(), uuid.Nil, a, first)
	require.NoError(t, err)
	require.Equal(t, a.expires, h.findTicket(raw, uuid.Nil, false, true).expires)
}

// Exercise archive/zip's size and offset fields without generating 4 GiB.
// CreateRaw supplies synthetic sizes only in this metadata test. Production
// computes CRC, hash and actual length as bytes pass through CreateHeader.
func TestArchiveZIP64Metadata(t *testing.T) {
	const big = uint64(1<<32) + 123
	for _, tc := range []struct{ offset, size uint64 }{{big, 0}, {0, big}, {big, big}} {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		zw.SetOffset(int64(tc.offset))
		_, err := zw.CreateRaw(&zip.FileHeader{Name: "x", Method: zip.Store, UncompressedSize64: tc.size, CompressedSize64: tc.size})
		require.NoError(t, err)
		require.NoError(t, zw.Close())
		b := buf.Bytes()
		index := bytes.Index(b, []byte("PK\x01\x02"))
		require.Positive(t, index)
		require.True(t, bytes.Contains(b, []byte("PK\x06\x06")))
		central := b[index:]
		le := binary.LittleEndian
		extra := central[47:]
		require.EqualValues(t, 1, le.Uint16(extra))
		extra = extra[4:]
		if tc.size != 0 {
			require.EqualValues(t, 0xffffffff, le.Uint32(central[24:]))
			require.Equal(t, tc.size, le.Uint64(extra))
			require.Equal(t, tc.size, le.Uint64(extra[8:]))
			extra = extra[16:]
		}
		if tc.offset != 0 {
			require.EqualValues(t, 0xffffffff, le.Uint32(central[42:]))
			require.Equal(t, tc.offset, le.Uint64(extra))
		}
	}
}

type brokenArchiveSink struct{}

func (brokenArchiveSink) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestArchiveWriterFailures(t *testing.T) {
	m := manifest{entries: []*entry{{node: node{root: root{Kind: "folder"}}, Path: "folder/"}}}
	require.ErrorIs(t, m.write(t.Context(), brokenArchiveSink{}), io.ErrClosedPipe)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, m.write(ctx, io.Discard), context.Canceled)
	for _, size := range []int64{0, 2} {
		e := &entry{node: node{Size: size}, reader: io.NopCloser(strings.NewReader("a"))}
		require.ErrorIs(t, writeEntry(t.Context(), io.Discard, e, make([]byte, 2)), errContent)
	}
}

type entryReadProbe struct {
	source   *strings.Reader
	finalErr error
	requests []int
	total    int
}

func (p *entryReadProbe) Read(b []byte) (int, error) {
	p.requests = append(p.requests, len(b))
	n, err := p.source.Read(b)
	p.total += n
	if n > 0 && p.source.Len() == 0 && p.finalErr != nil {
		return n, p.finalErr
	}
	return n, err
}

func TestArchiveEntryReadBounds(t *testing.T) {
	const block = "abcdefgh"
	for _, tc := range []struct {
		name              string
		size              int64
		source, expected  string
		finalErr, wantErr error
		requests          []int
		read              int
		sent              string
	}{
		{"empty", 0, "", "", nil, nil, []int{1}, 0, ""},
		{"empty_extra", 0, "!", "", nil, errContent, []int{1}, 1, ""},
		{"exact", 8, block, block, nil, nil, []int{8, 1}, 8, block},
		{"short_tail", 10, block + "ij", block + "ij", nil, nil, []int{8, 3, 1}, 10, block + "ij"},
		{"data_and_eof", 3, "abc", "abc", io.EOF, nil, []int{4}, 3, "abc"},
		{"early_eof", 4, "abc", "abcd", nil, errContent, []int{5, 2}, 3, "abc"},
		{"data_and_error", 3, "abc", "abc", io.ErrUnexpectedEOF, io.ErrUnexpectedEOF, []int{4}, 3, "abc"},
		{"one_extra", 8, block + "!", block, io.EOF, errContent, []int{8, 1}, 9, block},
		{"oversized", 10, block + strings.Repeat("x", 1<<20), block + "xx", nil, errContent, []int{8, 3}, 11, block},
		{"wrong_digest", 3, "abc", "xyz", nil, errContent, []int{4, 1}, 3, "abc"},
		{"no_overflow", math.MaxInt64, "", "", nil, errContent, []int{8}, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := &entryReadProbe{source: strings.NewReader(tc.source), finalErr: tc.finalErr}
			sum := sha256.Sum256([]byte(tc.expected))
			e := &entry{node: node{Size: tc.size, Digest: sum[:]}, reader: io.NopCloser(probe)}
			var dst bytes.Buffer
			err := writeEntry(t.Context(), &dst, e, make([]byte, len(block)))
			require.ErrorIs(t, err, tc.wantErr)
			require.Equal(t, tc.requests, probe.requests)
			require.Equal(t, tc.read, probe.total)
			require.Equal(t, tc.sent, dst.String())
		})
	}
}
