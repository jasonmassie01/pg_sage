package ownerfile

import (
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// Read back the real Windows descriptor. Administrators can be the token's
// default owner even when the user who created the file is a different SID.
func TestCreatePinsTheProcessUserAndProtectsTheACL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new private file")
	f, err := Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !owner.Equals(user.User.Sid) {
		t.Fatalf("new file does not belong to the process user: %v", err)
	}
	control, _, err := sd.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("new file can inherit permissions: %v", err)
	}
	if got, err := Read(path, "key"); err != nil || got != "" {
		t.Fatalf("private empty file read returned %d bytes and %v", len(got), err)
	}
}

// These descriptors exercise mismatched owners without requiring privileges
// to transfer ownership of a real file. Concurrent creation, ACL repair and
// size limits are covered by the existing file lifecycle tests.
func TestCheckDescriptorRequiresTheProcessOwnerAndACL(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sid := user.User.Sid.String()
	dacl := "D:P(A;;FA;;;" + sid + ")"
	for _, tc := range []struct{ name, sddl, want string }{
		{"absent owner", dacl, "cannot determine"},
		{"wrong owner", "O:BA" + dacl, "process user"},
		{"wrong owner, admin access", "O:BAD:P(A;;FA;;;BA)", "process user"},
		{"missing DACL", "O:" + sid, "access list"},
		{"extra reader", "O:" + sid + dacl + "(A;;FR;;;BU)", "icacls"},
		{"owner only", "O:" + sid + dacl, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sd, err := windows.SecurityDescriptorFromString(tc.sddl)
			if err != nil {
				t.Fatal(err)
			}
			err = checkDescriptor("fixture", sd, user.User.Sid)
			if tc.want == "" {
				if err != nil {
					t.Fatal("rejected the process user's private descriptor")
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("expected a refusal mentioning %q", tc.want)
			}
		})
	}
}
