//go:build !linux || android

package accountegress

func GuardSetupCommand([]string) error { return errGuardUnsupported }
