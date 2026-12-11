//go:build !windows

package node

import "os"

func protectLauncherIndex(f *os.File, _ string) error { return protectIdentityFile(f) }
