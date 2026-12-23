//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// As the installed agent: a policy file is used only when nobody but root could
// have put it there or can take it away.
func TestPolicyFileAsRootNeedsATrustedPath(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs the agent running as root, as installed")
	}
	const other = 12345
	setup := func(t *testing.T) (dir, file string) {
		t.Helper()
		// /tmp is shared and sticky, as a directory further up may be.
		top, err := os.MkdirTemp("/tmp", "openrmm-policy-test-*")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(top) })
		dir = filepath.Join(top, "etc", "rmm-agent")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		file = filepath.Join(dir, "policy.json")
		if err := os.WriteFile(file, []byte(`{"execution_policy":"sandbox_only"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		return dir, file
	}
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	accepted := func(t *testing.T, file string) {
		t.Helper()
		if pol := loadLocalPolicy(file, true, ""); pol.LoadError != "" || pol.ExecutionPolicy != PolicySandboxOnly {
			t.Fatalf("a trusted policy was not applied: %+v", pol)
		}
	}
	refused := func(t *testing.T, file, want string) {
		t.Helper()
		pol := loadLocalPolicy(file, true, "")
		if pol.ExecutionPolicy != PolicyReadOnly || !strings.Contains(pol.LoadError, want) {
			t.Fatalf("policy = %+v, want read_only because %q", pol, want)
		}
	}
	t.Run("control", func(t *testing.T) { _, file := setup(t); accepted(t, file) })
	t.Run("control: through a link of root's", func(t *testing.T) {
		dir, _ := setup(t)
		link := filepath.Join(filepath.Dir(dir), "link")
		must(t, os.Symlink(dir, link))
		accepted(t, filepath.Join(link, "policy.json"))
	})
	t.Run("file of another owner", func(t *testing.T) {
		_, file := setup(t)
		must(t, os.Chown(file, other, 0))
		refused(t, file, "is owned by uid 12345")
	})
	t.Run("file others may write", func(t *testing.T) {
		_, file := setup(t)
		must(t, os.Chmod(file, 0o666))
		refused(t, file, "is writable by group or others")
	})
	t.Run("its directory shared", func(t *testing.T) {
		dir, file := setup(t)
		must(t, os.Chmod(dir, 0o777|os.ModeSticky))
		refused(t, file, "policy directory")
	})
	t.Run("a directory further up of another owner", func(t *testing.T) {
		dir, file := setup(t)
		must(t, os.Chown(filepath.Dir(dir), other, 0))
		refused(t, file, "is owned by uid 12345")
	})
	t.Run("a directory further up others may write", func(t *testing.T) {
		dir, file := setup(t)
		must(t, os.Chmod(filepath.Dir(dir), 0o777))
		refused(t, file, "is writable by group or others")
	})
	t.Run("a link that leads through somebody's directory", func(t *testing.T) {
		dir, _ := setup(t)
		theirs := filepath.Join(filepath.Dir(filepath.Dir(dir)), "home")
		must(t, os.MkdirAll(filepath.Join(theirs, "etc"), 0o755))
		must(t, os.WriteFile(filepath.Join(theirs, "etc", "policy.json"), []byte(`{"execution_policy":"full"}`), 0o644))
		must(t, os.Chown(theirs, other, 0))
		link := filepath.Join(filepath.Dir(dir), "link")
		must(t, os.Symlink(filepath.Join(theirs, "etc"), link))
		refused(t, filepath.Join(link, "policy.json"), "is owned by uid 12345")
	})
	// Both ends of the way are root's, but somebody else chooses one in between.
	t.Run("a link through a link of another owner", func(t *testing.T) {
		dir, _ := setup(t)
		top := filepath.Dir(filepath.Dir(dir))
		shared := filepath.Join(top, "shared")
		must(t, os.Mkdir(shared, 0o755))
		must(t, os.Chmod(shared, 0o777|os.ModeSticky))
		theirs := filepath.Join(shared, "theirs")
		must(t, os.Symlink(dir, theirs))
		must(t, os.Lchown(theirs, other, 0))
		link := filepath.Join(filepath.Dir(dir), "link")
		must(t, os.Symlink(theirs, link))
		refused(t, filepath.Join(link, "policy.json"), "is owned by uid 12345")
		must(t, os.Lchown(theirs, 0, 0))
		accepted(t, filepath.Join(link, "policy.json"))
	})
	t.Run("control: a relative link", func(t *testing.T) {
		dir, _ := setup(t)
		link := filepath.Join(filepath.Dir(dir), "link")
		must(t, os.Symlink("../etc/./"+filepath.Base(dir), link))
		accepted(t, filepath.Join(link, "policy.json"))
	})
	t.Run("a link to itself", func(t *testing.T) {
		dir, _ := setup(t)
		link := filepath.Join(filepath.Dir(dir), "link")
		must(t, os.Symlink("link", link))
		if err := onlyRootLeadsTo(link); err == nil || !strings.Contains(err.Error(), "too many links") {
			t.Fatalf("err = %v", err)
		}
	})
}

// A named pipe would keep the agent waiting for a writer.
func TestPolicyFileThatIsAPipeIsRefused(t *testing.T) {
	pipe := filepath.Join(t.TempDir(), "policy.json")
	if err := unix.Mkfifo(pipe, 0o600); err != nil {
		t.Skip(err)
	}
	if pol := loadLocalPolicy(pipe, true, ""); pol.ExecutionPolicy != PolicyReadOnly || !strings.Contains(pol.LoadError, "regular file") {
		t.Fatalf("policy = %+v", pol)
	}
}
