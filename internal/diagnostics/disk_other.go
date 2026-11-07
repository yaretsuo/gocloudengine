//go:build !linux

package diagnostics

import "errors"

func diskAvailable(string) (uint64, uint64, error) { return 0, 0, errors.ErrUnsupported }
