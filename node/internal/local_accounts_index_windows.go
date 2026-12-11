package node

import (
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// A LocalSystem Node creates the CLI index for the user who owns the installed
// identity. Read the protected descriptor only. Never grant write access to a
// launcher or copy inherited, group, or conditional grants from a custom ACL.
func protectLauncherIndex(file *os.File, identity string) error {
	if err := protectIdentityFile(file); err != nil {
		return err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	if !user.User.Sid.IsWellKnown(windows.WinLocalSystemSid) {
		return nil
	}
	if identity == "" {
		identity, err = DefaultIdentityFile()
		if err != nil {
			return nil
		}
	}
	ref, err := windows.GetNamedSecurityInfo(identity, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return nil
	} // No owner grant can be established.
	defer runtime.KeepAlive(ref)
	control, _, err := ref.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		return nil
	}
	acl, _, err := ref.DACL()
	if err != nil || acl == nil {
		return nil
	}
	extra := ""
	for i := uint16(0); i < acl.AceCount; i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, uint32(i), &ace); err != nil {
			return err
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return nil
		}
		if ace.Header.AceFlags != 0 || ace.Mask&(windows.GENERIC_READ|windows.GENERIC_ALL|windows.FILE_READ_DATA) == 0 {
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if sid.IsWellKnown(windows.WinLocalSystemSid) || sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
			continue
		}
		_, _, kind, err := sid.LookupAccount("")
		if err == nil && kind == windows.SidTypeUser {
			extra += "(A;;FR;;;" + sid.String() + ")"
		}
	}
	if extra == "" {
		return nil
	}
	desc, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)(A;;FA;;;BA)" + extra)
	if err != nil {
		return err
	}
	dacl, _, err := desc.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(file.Name(), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}
