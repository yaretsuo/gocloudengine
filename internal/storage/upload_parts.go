package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

var (
	// ErrUploadBusy reports that another request holds the storage lock.
	ErrUploadBusy = errors.New("upload storage is busy")
	// ErrPartSize reports a body whose length differs from its fixed range.
	ErrPartSize = errors.New("upload part has incorrect length")
	// ErrStageIntegrity reports a mismatch between the inode and journal.
	ErrStageIntegrity = errors.New("upload staging integrity check failed")
)

func chunkPath(id UploadIdentity) (string, error) {
	dir, err := uploadTempDirectory(id)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, id.OperationID.String()), nil
}

// WriteUploadPart writes a strictly bounded range at the confirmed offset.
// The caller holds LockUpload from DB confirmation to acknowledgment. On
// failure an unconfirmed suffix can remain and is overwritten at that offset.
func (l *Local) WriteUploadPart(ctx context.Context, id UploadIdentity, from, length, size int64, src io.Reader) (sum [sha256.Size]byte, err error) {
	if l.readOnly {
		return sum, ErrReadOnly
	}
	if from < 0 || from > size || length < 0 || length > size-from {
		return sum, ErrPartSize
	}
	if err := ctx.Err(); err != nil {
		return sum, err
	}
	tmp, err := chunkPath(id)
	if err != nil {
		return sum, err
	}
	if from == 0 {
		if err := l.root.MkdirAll(filepath.Dir(tmp), 0o750); err != nil {
			return sum, err
		}
	}
	flags := os.O_WRONLY
	if from == 0 {
		flags |= os.O_CREATE
	}
	f, err := l.root.OpenFile(tmp, flags, 0o600)
	if err != nil {
		return sum, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	info, err := f.Stat()
	if err != nil {
		return sum, err
	}
	if !info.Mode().IsRegular() || info.Size() < from || info.Size() > from+length {
		return sum, ErrStageIntegrity
	}
	hash := sha256.New()
	bounded := &ctxReader{ctx: ctx, r: src}
	writer := io.MultiWriter(io.NewOffsetWriter(f, from), hash)
	if err := copyPart(writer, bounded, length); err != nil {
		return sum, err
	}
	if err := l.syncFile(f); err != nil {
		return sum, err
	}
	if from == 0 {
		// First acknowledgment also makes the inode and parent entries durable.
		if err := l.syncDirectoryChain(filepath.Dir(tmp)); err != nil {
			return sum, err
		}
	}
	copy(sum[:], hash.Sum(nil))
	return sum, ctx.Err()
}

// MatchUploadPart confirms an exact retry without writing the staging inode.
func (l *Local) MatchUploadPart(ctx context.Context, id UploadIdentity, from, length int64, complete bool, src io.Reader) (bool, error) {
	f, _, size, err := l.OpenUploadStage(ctx, id, complete)
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	if from < 0 || from > size || length <= 0 || length > size-from {
		return false, ErrStageIntegrity
	}
	incoming := sha256.New()
	if err := copyPart(incoming, &ctxReader{ctx: ctx, r: src}, length); err != nil {
		return false, err
	}
	saved := sha256.New()
	if _, err := io.CopyN(saved, &ctxReader{ctx: ctx, r: io.NewSectionReader(f, from, length)}, length); err != nil {
		return false, err
	}
	return bytes.Equal(incoming.Sum(nil), saved.Sum(nil)), ctx.Err()
}

func copyPart(dst io.Writer, src io.Reader, length int64) error {
	if _, err := io.CopyN(dst, src, length); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return ErrPartSize
		}
		return err
	}
	var extra [1]byte
	n, err := io.ReadFull(src, extra[:])
	if n != 0 {
		return ErrPartSize
	}
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// OpenUploadStage can recover the same inode from its canonical name after a
// crash between durable link publication and T2. Callers must verify the
// complete prefix before treating the canonical path as ready to commit.
func (l *Local) OpenUploadStage(ctx context.Context, id UploadIdentity, complete bool) (*os.File, bool, int64, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, 0, err
	}
	tmp, err := chunkPath(id)
	if err != nil {
		return nil, false, 0, err
	}
	published := false
	f, err := l.root.Open(tmp)
	if complete && errors.Is(err, fs.ErrNotExist) {
		f, err = l.root.Open(filepath.FromSlash(id.Key))
		published = true
	}
	if err != nil {
		return nil, false, 0, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, false, 0, errors.Join(err, ErrStageIntegrity)
	}
	return f, published, info.Size(), nil
}

// PublishUploadStage reuses the already verified inode. A retry in the
// link/unlink window must prove the two names identify the same inode.
func (l *Local) PublishUploadStage(ctx context.Context, id UploadIdentity, f *os.File, published bool) error {
	if l.readOnly {
		return ErrReadOnly
	}
	tmp, err := chunkPath(id)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := f.Chmod(0o640); err != nil {
		return err
	}
	if err := l.syncFile(f); err != nil {
		return err
	}
	key := filepath.FromSlash(id.Key)
	if !published {
		if err := l.publish(tmp, id.Key); err != nil && !errors.Is(err, ErrAlreadyExists) {
			return err
		}
	}
	staged, err := f.Stat()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPublicationUncertain, err)
	}
	linked, err := l.root.Stat(key)
	if err != nil || !os.SameFile(staged, linked) {
		return errors.Join(ErrPublicationUncertain, ErrStageIntegrity, err)
	}
	if err := l.syncDirectoryChain(filepath.Dir(key)); err != nil {
		return fmt.Errorf("%w: %w", ErrPublicationUncertain, err)
	}
	if err := l.root.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %w", ErrPublicationUncertain, err)
	}
	if err := l.syncExistingAncestor(filepath.Dir(tmp)); err != nil {
		return fmt.Errorf("%w: %w", ErrPublicationUncertain, err)
	}
	return l.removeEmptyUploadDirs(filepath.Dir(tmp))
}

func (l *Local) syncDirectoryChain(dir string) error {
	for {
		if err := l.syncDirectory(dir); err != nil {
			return err
		}
		if dir == "." {
			return nil
		}
		dir = filepath.Dir(dir)
	}
}

// ExtendUploadPrefix binds the order and bytes of the acknowledged ranges.
func ExtendUploadPrefix(prefix []byte, part [sha256.Size]byte) [sha256.Size]byte {
	var input [2 * sha256.Size]byte
	copy(input[:sha256.Size], prefix)
	copy(input[sha256.Size:], part[:])
	return sha256.Sum256(input[:])
}

// HashUploadPrefix reads exactly the acknowledged ranges. Memory is independent
// of their number and length. Full is the ordinary SHA-256 of those bytes.
func HashUploadPrefix(ctx context.Context, r io.Reader, length, chunk int64) (prefix, full [sha256.Size]byte, sample []byte, err error) {
	if length < 0 || chunk <= 0 {
		return prefix, full, nil, ErrStageIntegrity
	}
	reading := &ctxReader{ctx: ctx, r: r}
	head := make([]byte, min(length, 512))
	if _, err := io.ReadFull(reading, head); err != nil {
		return prefix, full, nil, err
	}
	replay := io.MultiReader(bytes.NewReader(head), reading)
	whole, part := sha256.New(), sha256.New()
	writer := io.MultiWriter(whole, part)
	buffer := make([]byte, 32<<10)
	bounded := &io.LimitedReader{R: replay}
	for left := length; left > 0; {
		n := min(left, chunk)
		bounded.N = n
		actual, err := io.CopyBuffer(writer, bounded, buffer)
		if err != nil {
			return prefix, full, nil, err
		}
		if actual != n {
			return prefix, full, nil, io.ErrUnexpectedEOF
		}
		var sum [sha256.Size]byte
		copy(sum[:], part.Sum(sum[:0]))
		prefix = ExtendUploadPrefix(prefix[:], sum)
		part.Reset()
		left -= n
	}
	copy(full[:], whole.Sum(nil))
	return prefix, full, head, ctx.Err()
}
