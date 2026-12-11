package node

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestSSHRoleCachePreservesWindowsImageACL(t *testing.T) {
	source := filepath.Join(t.TempDir(), "mira.exe")
	if err := os.WriteFile(source, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	acl := func() string {
		desc, err := windows.GetNamedSecurityInfo(source, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		return desc.String()
	}
	before := acl()
	parent := filepath.Join(t.TempDir(), "roles")
	for i := 0; i < 2; i++ {
		singleImageRoles.Lock()
		singleImageRoles.self = ""
		singleImageRoles.Unlock()
		if _, err := ensureSingleImageOpenSSHRoles(source, parent); err != nil {
			t.Fatal(err)
		}
	}
	if acl() != before {
		t.Fatal("opening role cache changed the installed executable's permissions")
	}
}
