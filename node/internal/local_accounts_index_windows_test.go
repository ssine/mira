package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestServiceLauncherIndexForIdentityReader(t *testing.T) {
	current, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || !current.User.Sid.IsWellKnown(windows.WinLocalSystemSid) {
		t.Skip("requires a Windows service and an interactive account")
	}
	var token windows.Token
	if err := windows.WTSQueryUserToken(windows.WTSGetActiveConsoleSessionId(), &token); err != nil {
		t.Skip("requires an active console session")
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sid := user.User.Sid.String()
	for _, restricted := range []bool{false, true} {
		dir := t.TempDir()
		ref := filepath.Join(dir, "synthetic-reference")
		if err := os.WriteFile(ref, nil, 0600); err != nil {
			t.Fatal(err)
		}
		rules := "D:P"
		if restricted {
			rules += "(D;;FR;;;" + sid + ")"
		}
		rules += "(A;;FA;;;SY)(A;;FA;;;BA)(A;;FR;;;" + sid + ")(A;;FR;;;AU)"
		d, err := windows.SecurityDescriptorFromString(rules)
		if err != nil {
			t.Fatal(err)
		}
		acl, _, err := d.DACL()
		if err != nil {
			t.Fatal(err)
		}
		if err = windows.SetNamedSecurityInfo(ref, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, "index")
		if err = writeAccountFile(p, []byte("fixture"), func(f *os.File) error { return protectLauncherIndex(f, ref) }); err != nil {
			t.Fatal(err)
		}
		out, err := windows.GetNamedSecurityInfo(p, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		grants := out.String()
		if strings.Contains(grants, ";;;AU)") || strings.Contains(grants, "(A;;FA;;;"+sid+")") || strings.Contains(grants, "(A;;FR;;;"+sid+")") == restricted {
			t.Fatal("unexpected reader rights on launcher metadata")
		}
	}
}
