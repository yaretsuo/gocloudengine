//go:build !linux

package deployment

import (
	"errors"
	"os"
)

func LockWriters(string) (*os.File, error) {
	return nil, errors.New("OCI deployment requires Linux")
}

func InitSecrets() error {
	return errors.New("OCI deployment requires Linux")
}
