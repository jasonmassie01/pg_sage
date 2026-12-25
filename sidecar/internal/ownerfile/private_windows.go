package ownerfile

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Create applies a protected ACL at creation, before any key bytes exist.
// Using os.Chmod on Windows would only change the read-only attribute.
func Create(path string) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	// Elevated tokens may default to a group owner. Assign the same user
	// explicitly in both the owner field and the protected ACL.
	sid := user.User.Sid.String()
	desc, err := windows.SecurityDescriptorFromString(
		"O:" + sid + "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + sid + ")")
	if err != nil {
		return nil, err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: desc}
	sa.Length = uint32(unsafe.Sizeof(sa))
	handle, err := windows.CreateFile(p, windows.GENERIC_WRITE, 0, &sa, windows.CREATE_NEW,
		windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "create", Path: path, Err: err}
	}
	return os.NewFile(uintptr(handle), path), nil
}

func check(f *os.File, _ os.FileInfo) error {
	sd, err := windows.GetSecurityInfo(windows.Handle(f.Fd()), windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	runtime.KeepAlive(f)
	if err != nil {
		return fmt.Errorf("read the Windows file permissions: %w", err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return fmt.Errorf("identify the Windows process user: %w", err)
	}
	return checkDescriptor(f.Name(), sd, user.User.Sid)
}

func checkDescriptor(path string, sd *windows.SECURITY_DESCRIPTOR, processUser *windows.SID) error {
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return errors.New("cannot determine the Windows file owner")
	}
	if !owner.Equals(processUser) {
		return errors.New("the Windows process user must own this file. Check ownership with icacls")
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return errors.New("cannot verify the Windows access list")
	}
	defer runtime.KeepAlive(sd)
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var entry *windows.ACCESS_ALLOWED_ACE
		if err = windows.GetAce(acl, i, &entry); err != nil {
			return fmt.Errorf("read access rule: %w", err)
		}
		if entry.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE ||
			entry.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			continue
		}
		if entry.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return errors.New("unsupported access rule. Inspect the file with icacls")
		}
		sid := (*windows.SID)(unsafe.Pointer(&entry.SidStart))
		if sid.Equals(owner) || sid.IsWellKnown(windows.WinLocalSystemSid) ||
			sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
			continue
		}
		return denyExtraAccess(path, processUser, sid)
	}
	return nil
}

func denyExtraAccess(path string, user, extra *windows.SID) error {
	return fmt.Errorf("review access, then run icacls \"%s\" /inheritance:r /grant:r "+
		"\"*%s:R\" /remove:g \"*%s\"", path, user.String(), extra.String())
}
