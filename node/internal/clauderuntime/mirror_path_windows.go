package clauderuntime

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// Resolve directory junctions and symbolic links through the trusted handle.
// The reported transcript path is only a label, never a path to stat or open.
func physicalMirrorRel(projects, label string) (string, error) {
	dir, err := os.Open(projects)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	buf := make([]uint16, 32768)
	n, err := windows.GetFinalPathNameByHandle(windows.Handle(dir.Fd()), &buf[0], uint32(len(buf)), 0)
	if err != nil {
		return "", err
	}
	if n == 0 || n >= uint32(len(buf)) {
		return "", errors.New("invalid Claude projects directory")
	}
	root := mirrorDOSPath(windows.UTF16ToString(buf[:n]))
	label = mirrorDOSPath(label)
	if rel, err := filepath.Rel(root, label); err == nil && filepath.IsLocal(rel) {
		return rel, nil
	}

	// Some Windows launchers inherit a short TEMP or profile name. Match
	// either spelling per component, but only against aliases of this root.
	ptr, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return "", err
	}
	n, err = windows.GetShortPathName(ptr, &buf[0], uint32(len(buf)))
	if err != nil {
		return "", err
	}
	if n == 0 || n >= uint32(len(buf)) {
		return "", errors.New("invalid short Claude projects directory")
	}
	return mirrorAliasRel(root, windows.UTF16ToString(buf[:n]), label)
}

func mirrorDOSPath(path string) string {
	path = filepath.Clean(path)
	if rest, ok := strings.CutPrefix(path, `\\?\UNC\`); ok {
		return `\\` + rest
	}
	return strings.TrimPrefix(path, `\\?\`)
}

func mirrorAliasRel(root, short, label string) (string, error) {
	parts := strings.Split(root, `\`)
	aliases := strings.Split(short, `\`)
	reported := strings.Split(label, `\`)
	if len(parts) != len(aliases) || len(reported) <= len(parts) {
		return "", os.ErrInvalid
	}
	for i, part := range parts {
		if !strings.EqualFold(part, reported[i]) && !strings.EqualFold(aliases[i], reported[i]) {
			return "", os.ErrInvalid
		}
	}
	return strings.Join(reported[len(parts):], `\`), nil
}
