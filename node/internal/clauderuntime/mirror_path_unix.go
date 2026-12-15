//go:build !windows

package clauderuntime

import "path/filepath"

func physicalMirrorRel(projects, label string) (string, error) {
	root, err := filepath.EvalSymlinks(projects)
	if err != nil {
		return "", err
	}
	return filepath.Rel(root, label)
}
