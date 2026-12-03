package users

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"runtime/debug"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

const (
	argonMemory      = 64 * 1024 // KiB
	argonIterations  = 2
	argonParallelism = 4
	argonSaltLen     = 16
	argonKeyLen      = 32
)

// HashPassword returns an argon2id PHC string.
func HashPassword(password string) (string, error) {
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, argonIterations, argonMemory, argonParallelism, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemory, argonIterations, argonParallelism,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	), nil
}

// VerifyPassword compares password with an argon2id PHC string in constant time.
// A malformed hash is an error; a mismatch is (false, nil).
func VerifyPassword(encoded, password string) (bool, error) {
	return verifyPassword(encoded, password, false)
}

// VerifyPasswordWithReclaim collects unused heap before and after a stored
// hash that requires more memory than the current policy. The caller must
// hold its password slot until this function returns.
func VerifyPasswordWithReclaim(encoded, password string) (bool, error) {
	return verifyPassword(encoded, password, true)
}

func verifyPassword(encoded, password string, reclaim bool) (bool, error) {
	params, salt, want, err := parsePHC(encoded)
	if err != nil {
		return false, err
	}
	if reclaim && params.memory > argonMemory {
		// In the small cgroup, a single large Argon2 allocation can overlap
		// with resident, unreachable heap from earlier password checks.
		debug.FreeOSMemory()
		defer debug.FreeOSMemory()
	}
	got := argon2.IDKey([]byte(password), salt, params.iterations, params.memory, params.parallelism, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

type argonParams struct {
	memory      uint32
	iterations  uint32
	parallelism uint8
}

func parsePHC(encoded string) (argonParams, []byte, []byte, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return argonParams{}, nil, nil, errors.New("invalid argon2id hash format")
	}
	if parts[2] != fmt.Sprintf("v=%d", argon2.Version) {
		return argonParams{}, nil, nil, fmt.Errorf("unsupported argon2 version %q", parts[2])
	}

	var p argonParams
	for _, kv := range strings.Split(parts[3], ",") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return argonParams{}, nil, nil, errors.New("invalid argon2 params")
		}
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			return argonParams{}, nil, nil, fmt.Errorf("invalid argon2 param %q: %w", k, err)
		}
		switch k {
		case "m":
			p.memory = uint32(n)
		case "t":
			p.iterations = uint32(n)
		case "p":
			if n > 255 {
				return argonParams{}, nil, nil, errors.New("argon2 parallelism out of range")
			}
			p.parallelism = uint8(n)
		default:
			return argonParams{}, nil, nil, fmt.Errorf("unknown argon2 param %q", k)
		}
	}
	// Bound work factors so a tampered row cannot turn verification into a DoS.
	if p.memory < 8*1024 || p.memory > 256*1024 ||
		p.iterations < 1 || p.iterations > 10 ||
		p.parallelism < 1 || p.parallelism > 16 {
		return argonParams{}, nil, nil, errors.New("argon2 params out of range")
	}

	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) < 8 || len(salt) > 64 {
		return argonParams{}, nil, nil, errors.New("invalid argon2 salt")
	}
	key, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(key) < 16 || len(key) > 64 {
		return argonParams{}, nil, nil, errors.New("invalid argon2 key")
	}
	return p, salt, key, nil
}
