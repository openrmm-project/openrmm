//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/p1ngu/rmm/internal/protocol"
)

// TestSandboxedWindowsNetworkIdentityReport records who a sandboxed run is when
// it reaches this same computer by its network name, where Windows signs it in
// again with the credentials of its logon session. It compares the logon
// sessions the sandbox token could be derived from, so that the choice rests on
// what Windows does and not on what its documentation leaves open. It reports
// and does not judge: the runner may have no file sharing at all, which the
// control line shows.
func TestSandboxedWindowsNetworkIdentityReport(t *testing.T) {
	dir := t.TempDir()
	if err := restrictAgentDir(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "known.txt"), []byte("known"), 0o600); err != nil {
		t.Fatal(err)
	}
	if long, err := filepath.EvalSymlinks(dir); err == nil {
		dir = long
	}
	volume := filepath.VolumeName(dir)
	if len(volume) != 2 {
		t.Skipf("no drive letter in %s", dir)
	}
	shared := func(host, name string) string {
		return `\\` + host + `\` + volume[:1] + `$` + filepath.Join(strings.TrimPrefix(dir, volume), name)
	}

	// As a script sees it.
	ask := func(mode string) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		code, stdout, stderr := runScriptSpec(ctx, scriptSpec{Shell: "cmd", Mode: mode, Script: fmt.Sprintf(
			`type "%s" & echo x> "%s" & sc.exe \\127.0.0.1 qc OpenRMMNoSuchService & whoami.exe /user /fo csv /nh`,
			shared("localhost", "known.txt"), shared("localhost", "script-"+mode+".txt"))})
		_, err := os.Stat(filepath.Join(dir, "script-"+mode+".txt"))
		t.Logf("network identity, %s script: wrote=%v code=%d stdout=%q stderr=%q", mode, err == nil, code, stdout, stderr)
	}

	// As each candidate token sees it, on a thread that takes the token on.
	try := func(label string, token windows.Token, host string) {
		var access, start string
		func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			var thread windows.Token
			if err := windows.DuplicateTokenEx(token, windows.TOKEN_QUERY|windows.TOKEN_IMPERSONATE, nil,
				windows.SecurityImpersonation, windows.TokenImpersonation, &thread); err != nil {
				access = "duplicate: " + err.Error()
				return
			}
			defer thread.Close()
			if err := windows.SetThreadToken(nil, thread); err != nil {
				access = "take on: " + err.Error()
				return
			}
			_, readErr := os.ReadFile(shared(host, "known.txt"))
			writeErr := os.WriteFile(shared(host, strings.ReplaceAll(label, " ", "-")+".txt"), []byte("x"), 0o600)
			machine, _ := windows.UTF16PtrFromString(`\\` + host)
			manager, scmErr := windows.OpenSCManager(machine, nil, windows.SC_MANAGER_CREATE_SERVICE)
			if scmErr == nil {
				_ = windows.CloseServiceHandle(manager)
			}
			_, localErr := os.ReadFile(filepath.Join(dir, "known.txt"))
			if err := windows.RevertToSelf(); err != nil {
				panic(err)
			}
			access = fmt.Sprintf("read=%v write=%v services=%v; by its path: read=%v", readErr, writeErr, scmErr, localErr)
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe"), "/c", "exit 7")
		cmd.Dir = os.Getenv("SystemRoot")
		cmd.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(token), CreationFlags: windows.CREATE_NO_WINDOW}
		start = fmt.Sprint(cmd.Run())
		t.Logf("network identity, %s at %s: %s; a program of it ends with %s (7 is right)", label, host, access, start)
	}

	if err := ensureSandboxDesktopAccess(); err != nil {
		t.Fatal(err)
	}
	var own windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(),
		windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY|windows.TOKEN_ASSIGN_PRIMARY|windows.TOKEN_ADJUST_DEFAULT, &own); err != nil {
		t.Fatal(err)
	}
	defer own.Close()
	bases := []struct {
		label string
		token windows.Token
	}{{"own session", own}}
	for _, logon := range []struct {
		label, user, domain, password string
		kind, provider                uintptr
	}{
		{"new credentials", "openrmm-sandbox", ".", "not-an-account", 9, 3},
		{"local service", "LocalService", "NT AUTHORITY", "", 5, 0},
	} {
		token, err := testLogon(logon.user, logon.domain, logon.password, logon.kind, logon.provider)
		if err != nil {
			t.Logf("network identity, %s: no logon: %v", logon.label, err)
			continue
		}
		defer token.Close()
		bases = append(bases, struct {
			label string
			token windows.Token
		}{logon.label, token})
	}

	ask(protocol.ExecSandboxed)
	for _, base := range bases {
		jobSID, err := newJobSandboxSID()
		if err != nil {
			t.Fatal(err)
		}
		restricted, _, err := restrictSandboxToken(base.token, jobSID)
		if err != nil {
			t.Logf("network identity, %s: no sandbox token: %v", base.label, err)
			continue
		}
		defer restricted.Close()
		try(base.label, restricted, "localhost")
		try(base.label, restricted, "127.0.0.1")
	}
	// The control comes last: a connection it opens could serve the others.
	try("control", own, "localhost")
	ask(protocol.ExecElevated)
}

func testLogon(user, domain, password string, kind, provider uintptr) (windows.Token, error) {
	var text [3]*uint16
	for i, s := range []string{user, domain, password} {
		p, err := windows.UTF16PtrFromString(s)
		if err != nil {
			return 0, err
		}
		text[i] = p
	}
	var token windows.Token
	r, _, err := sandboxAdvapi32.NewProc("LogonUserW").Call(uintptr(unsafe.Pointer(text[0])), uintptr(unsafe.Pointer(text[1])),
		uintptr(unsafe.Pointer(text[2])), kind, provider, uintptr(unsafe.Pointer(&token)))
	if r == 0 {
		return 0, err
	}
	return token, nil
}
