//go:build !windows

package node

import "os"

func prepareSSHRoleDirectory(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	return dir, os.Chmod(dir, 0700)
}
