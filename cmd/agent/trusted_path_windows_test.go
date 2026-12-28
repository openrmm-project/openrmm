package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// setTestSecurity gives path the owner and the permissions of sddl. Naming an
// owner that is not the caller needs a privilege, which an administrator and
// SYSTEM hold and have to turn on.
func setTestSecurity(t *testing.T, path, sddl string) {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	info := windows.SECURITY_INFORMATION(0)
	owner, _, err := sd.Owner()
	if err != nil {
		t.Fatal(err)
	}
	if owner != nil {
		// Off again afterwards, so the code under test does not get by on it.
		defer enableTestPrivilege(t, "SeRestorePrivilege")()
		info |= windows.OWNER_SECURITY_INFORMATION
	}
	dacl, _, err := sd.DACL()
	if err != nil && !errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND) {
		t.Fatal(err)
	}
	if dacl != nil {
		info |= windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, info, owner, nil, dacl, nil); err != nil {
		t.Skipf("cannot set %s on %s: %v", sddl, path, err)
	}
}

func enableTestPrivilege(t *testing.T, name string) (disable func()) {
	t.Helper()
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &token); err != nil {
		t.Fatal(err)
	}
	name16, err := windows.UTF16PtrFromString(name)
	if err != nil {
		t.Fatal(err)
	}
	privileges := windows.Tokenprivileges{PrivilegeCount: 1}
	if err := windows.LookupPrivilegeValue(nil, name16, &privileges.Privileges[0].Luid); err != nil {
		t.Fatal(err)
	}
	privileges.Privileges[0].Attributes = windows.SE_PRIVILEGE_ENABLED
	if err := windows.AdjustTokenPrivileges(token, false, &privileges, 0, nil, nil); err != nil {
		t.Skipf("cannot enable %s: %v", name, err)
	}
	return func() {
		privileges.Privileges[0].Attributes = 0
		_ = windows.AdjustTokenPrivileges(token, false, &privileges, 0, nil, nil)
		token.Close()
	}
}

func makeJunction(t *testing.T, link, target string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Skipf("cannot create a junction: %v %s", err, out)
	}
}

func testUserSID(t *testing.T) string {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	return user.User.Sid.String()
}

func descriptorOf(t *testing.T, path string) *windows.SECURITY_DESCRIPTOR {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	return sd
}

// Any user may add folders to ProgramData, so what already sits where the job
// directories go may be somebody's junction or folder. The agent works in one
// of its own instead, and leaves what the other led to as it was.
func TestSandboxBaseReplacesAPlantedFolder(t *testing.T) {
	me := testUserSID(t)
	for _, level := range []string{"OpenRMM", filepath.Join("OpenRMM", "sandbox")} {
		t.Run("junction at "+level, func(t *testing.T) {
			root, elsewhere := t.TempDir(), t.TempDir()
			before := descriptorOf(t, elsewhere).String()
			link := filepath.Join(root, level)
			if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
				t.Fatal(err)
			}
			makeJunction(t, link, elsewhere)
			base, err := sandboxBaseIn(root, me)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(base, "probe"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if left, _ := os.ReadDir(elsewhere); len(left) != 0 {
				t.Errorf("the agent wrote through the junction: %v", left)
			}
			if after := descriptorOf(t, elsewhere).String(); after != before {
				t.Errorf("the target of the junction changed from %s to %s", before, after)
			}
		})
	}
	t.Run("folder of another user", func(t *testing.T) {
		root := t.TempDir()
		planted := filepath.Join(root, "OpenRMM")
		if err := os.MkdirAll(filepath.Join(planted, "sandbox"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(planted, "theirs"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		// S-1-5-32-546 is Guests: neither the agent nor an administrator.
		setTestSecurity(t, planted, "O:S-1-5-32-546D:P(A;OICI;FA;;;WD)")
		if _, err := sandboxBaseIn(root, me); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(planted, "theirs")); err == nil {
			t.Error("the folder of another user is still in use")
		}
		if kept, _ := filepath.Glob(filepath.Join(root, "OpenRMM.refused-*", "theirs")); len(kept) != 1 {
			t.Errorf("what the folder held was not kept: %v", kept)
		}
	})
}

// The owner of a planted folder can shut SYSTEM out of it. It is moved all the
// same.
func TestSandboxBaseReplacesAFolderClosedToTheAgent(t *testing.T) {
	me, root := testUserSID(t), t.TempDir()
	planted := filepath.Join(root, "OpenRMM")
	if err := os.Mkdir(planted, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Taken back in two steps: the owner may then change the permissions.
		defer enableTestPrivilege(t, "SeTakeOwnershipPrivilege")()
		left, _ := filepath.Glob(filepath.Join(root, "OpenRMM*"))
		for _, dir := range left {
			setTestSecurity(t, dir, "O:BA")
			setTestSecurity(t, dir, "D:P(A;OICI;FA;;;WD)")
		}
	})
	setTestSecurity(t, planted, "O:S-1-5-32-546D:P(A;;FA;;;BG)")
	base, err := sandboxBaseIn(root, me)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "probe"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if moved, _ := filepath.Glob(filepath.Join(root, "OpenRMM.refused-*")); len(moved) != 1 {
		t.Errorf("moved = %v", moved)
	}
}

// The legitimate case: the first run creates the folders, later runs keep them
// and what other runs have in them, and only their owners may change them.
func TestSandboxBaseIsCreatedOnceAndClosed(t *testing.T) {
	me, root := testUserSID(t), t.TempDir()
	base, err := sandboxBaseIn(root, me)
	if err != nil {
		t.Fatal(err)
	}
	running := filepath.Join(base, "another-run")
	if err := os.Mkdir(running, 0o700); err != nil {
		t.Fatal(err)
	}
	if again, err := sandboxBaseIn(root, me); err != nil || again != base {
		t.Fatalf("second run: %s %v", again, err)
	}
	if _, err := os.Stat(running); err != nil {
		t.Fatalf("a run lost its directory to the next one: %v", err)
	}
	for _, dir := range []string{filepath.Dir(base), base} {
		dacl := descriptorOf(t, dir).String()
		if !strings.Contains(dacl, "D:P") || !strings.Contains(dacl, "0x1200a9;;;BU") {
			t.Errorf("%s has %s", dir, dacl)
		}
	}
}

func TestDescriptorCheckReadsEveryKindOfEntry(t *testing.T) {
	for name, tc := range map[string]struct {
		sddl string
		mask uint32
		ok   bool
	}{
		"privileged only":             {"O:SYD:(A;;FA;;;SY)(A;;FA;;;BA)", windowsFileWriteMask, true},
		"others read":                 {"O:BAD:(A;;FA;;;SY)(A;;FR;;;BU)", windowsFileWriteMask, true},
		"others denied":               {"O:BAD:(D;;FA;;;BU)(A;;FA;;;SY)", windowsFileWriteMask, true},
		"others write":                {"O:BAD:(A;;FA;;;SY)(A;;FW;;;BU)", windowsFileWriteMask, false},
		"others own it":               {"O:BUD:(A;;FA;;;SY)", windowsFileWriteMask, false},
		"conditional grant":           {`O:BAD:(A;;FA;;;SY)(XA;;FA;;;BU;(Member_of {SID(BA)}))`, windowsFileWriteMask, false},
		"object grant":                {"O:BAD:(A;;FA;;;SY)(OA;;FA;00000000-0000-0000-0000-000000000001;;BU)", windowsFileWriteMask, false},
		"no permissions at all":       {"O:BA", windowsFileWriteMask, false},
		"add folders, as C:\\ grants": {"O:SYD:(A;;FA;;;SY)(A;;0x4;;;AU)(A;OICIIO;FA;;;AU)", windowsDirSwapMask, true},
		"delete what others own":      {"O:SYD:(A;;FA;;;SY)(A;;0x40;;;AU)", windowsDirSwapMask, false},
	} {
		sd, err := windows.SecurityDescriptorFromString(tc.sddl)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := descriptorOnlyPrivilegedMay(sd, tc.mask); (err == nil) != tc.ok {
			t.Errorf("%s: %v, want accepted=%v", name, err, tc.ok)
		}
	}
}

// As the installed agent: a policy file is used only when nobody but SYSTEM and
// Administrators could have put it there or can take it away.
func TestPolicyFileAsSystemNeedsATrustedPath(t *testing.T) {
	if !runningAsLocalSystem() {
		t.Skip("needs the agent running as LocalSystem, as installed")
	}
	const closed = "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	setup := func(t *testing.T) (dir, file string) {
		t.Helper()
		// Not t.TempDir(): a temporary folder of the system may be open to others
		// further up.
		root, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
		if err != nil {
			t.Fatal(err)
		}
		top, err := os.MkdirTemp(root, "openrmm-policy-test-*")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(top) })
		setTestSecurity(t, top, closed)
		dir = filepath.Join(top, "agent")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		file = filepath.Join(dir, "policy.json")
		if err := os.WriteFile(file, []byte(`{"execution_policy":"sandbox_only"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		setTestSecurity(t, dir, closed)
		setTestSecurity(t, file, "O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)")
		return dir, file
	}
	t.Run("control", func(t *testing.T) {
		_, file := setup(t)
		if pol := loadLocalPolicy(file, true, ""); pol.LoadError != "" || pol.ExecutionPolicy != PolicySandboxOnly {
			t.Fatalf("a trusted policy was not applied: %+v", pol)
		}
	})
	refused := func(t *testing.T, file, want string) {
		t.Helper()
		pol := loadLocalPolicy(file, true, "")
		if pol.ExecutionPolicy != PolicyReadOnly || !strings.Contains(pol.LoadError, want) {
			t.Fatalf("policy = %+v, want read_only because %q", pol, want)
		}
	}
	t.Run("file others may write", func(t *testing.T) {
		_, file := setup(t)
		setTestSecurity(t, file, "O:BAD:P(A;;FA;;;SY)(A;;FW;;;BU)")
		refused(t, file, "S-1-5-32-545")
	})
	t.Run("file of another owner", func(t *testing.T) {
		_, file := setup(t)
		setTestSecurity(t, file, "O:BUD:P(A;;FA;;;SY)")
		refused(t, file, "is owned by")
	})
	t.Run("directory others may empty", func(t *testing.T) {
		dir, file := setup(t)
		setTestSecurity(t, dir, "O:BAD:P(A;;FA;;;SY)(A;;0x40;;;BU)")
		refused(t, file, "policy directory")
	})
	t.Run("directory of another owner above", func(t *testing.T) {
		dir, file := setup(t)
		setTestSecurity(t, filepath.Dir(dir), "O:BUD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)")
		refused(t, file, "is owned by")
	})
	t.Run("through a junction", func(t *testing.T) {
		dir, _ := setup(t)
		link := filepath.Join(filepath.Dir(dir), "link")
		makeJunction(t, link, dir)
		refused(t, filepath.Join(link, "policy.json"), "reparse point")
	})
}

// The directory of a run goes even when something in it is closed to the agent.
func TestSandboxDirectoryClosedToTheAgentIsRemoved(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "openrmm-sandbox-test")
	closed := filepath.Join(dir, "closed")
	if err := os.MkdirAll(closed, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(closed, "file"), []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	setTestSecurity(t, closed, "D:P(D;OICI;FA;;;SY)(D;OICI;FA;;;BA)(D;OICI;FA;;;"+testUserSID(t)+")")
	if err := os.RemoveAll(dir); err == nil {
		t.Fatal("control: the folder was not closed to the agent")
	}
	removeSandboxDir(dir)
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Errorf("the directory is still there: %v", err)
	}
}
