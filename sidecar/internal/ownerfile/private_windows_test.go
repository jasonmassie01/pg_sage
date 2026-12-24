package ownerfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsRefusesExtraReaderAndAcceptsFixedACL(t *testing.T) {
	p := filepath.Join(t.TempDir(), "artificial fixture")
	f, err := Create(p)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(p, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	for _, extra := range []string{"(A;;FR;;;BU)", "(A;;FR;;;WD)", ""} {
		sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" +
			user.User.Sid.String() + ")" + extra)
		if err != nil {
			t.Fatal(err)
		}
		dacl, _, err := sd.DACL()
		if err != nil {
			t.Fatal(err)
		}
		flags := windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION
		err = windows.SetNamedSecurityInfo(p, windows.SE_FILE_OBJECT,
			windows.SECURITY_INFORMATION(flags), nil, nil, dacl, nil)
		if err != nil {
			t.Fatal(err)
		}
		got, err := Read(p, "password")
		if extra == "" {
			if err != nil || got != "fixture" {
				t.Fatalf("private ACL: %v", err)
			}
		} else if got != "" || err == nil || !strings.Contains(err.Error(), "icacls") {
			t.Fatalf("extra reader: %v", err)
		}
	}
}
