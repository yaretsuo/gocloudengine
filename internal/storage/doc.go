// Package storage stores immutable blobs under server-generated keys. Local
// publication's conditional durability contract and I/O-error uncertainty are
// specified in B6_IMPLEMENTATION.md; rename alone is insufficient. Callers must
// resolve journal state on the primary before authorizing destructive cleanup.
//
// Open's context bounds acquisition, not the returned stream's lifetime. The
// caller closes the stream after all reads/seeks, including HEAD and errors.
// Local reads use an OS file descriptor; cancellation cannot interrupt a blocked
// filesystem syscall. Close is required even when the acquisition context ends.
//
// A network backend must provide correct seeking/ranged reads, immutable size,
// independent reader lifetime and bounded I/O. S3 is not a drop-in replacement:
// publication, journal cleanup, directory walking and durability need their own
// capabilities/contracts. This package does not claim those implementations.
package storage
