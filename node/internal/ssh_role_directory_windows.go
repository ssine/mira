package node

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Set the ACL at creation. Reapplying a non-inheritable ACL to a populated
// directory can strip permissions from every hard link to the installed image.
func prepareSSHRoleDirectory(base string) (string, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	sid := user.User.Sid.String()
	dir := base + "-" + sid
	if err = os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		return "", err
	}
	rules := "D:P(A;;FA;;;SY)(A;;FA;;;BA)"
	if !user.User.Sid.IsWellKnown(windows.WinLocalSystemSid) {
		rules += "(A;;FA;;;" + sid + ")"
	}
	sd, err := windows.SecurityDescriptorFromString(rules)
	if err != nil {
		return "", err
	}
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return "", err
	}
	attr := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	if err = windows.CreateDirectory(name, &attr); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return "", err
	}
	attributes, err := windows.GetFileAttributes(name)
	if err != nil {
		return "", err
	}
	if attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || attributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return "", errors.New("invalid SSH role directory")
	}
	actual, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return "", err
	}
	control, _, err := actual.Control()
	if err != nil {
		return "", err
	}
	_, grants, has := strings.Cut(actual.String(), "(")
	_, want, _ := strings.Cut(sd.String(), "(")
	if !has || control&windows.SE_DACL_PROTECTED == 0 || grants != want {
		return "", errors.New("unexpected permissions on SSH role directory")
	}
	return dir, nil
}
