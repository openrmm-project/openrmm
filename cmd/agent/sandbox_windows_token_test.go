//go:build windows

package main

import (
	"context"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/p1ngu/rmm/internal/protocol"
	"golang.org/x/sys/windows"
)

// processTokenDACL reads the DACL of a process's token object, as text and as
// the number of entries that give a per-job SID exactly sandboxTokenRights.
func processTokenDACL(t *testing.T, pid int) (sddl string, jobEntries int) {
	t.Helper()
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(process)
	var token windows.Token
	if err := windows.OpenProcessToken(process, windows.READ_CONTROL, &token); err != nil {
		t.Fatal(err)
	}
	defer token.Close()
	sd, err := windows.GetSecurityInfo(windows.Handle(token), windows.SE_KERNEL_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		t.Fatalf("no DACL: %v", err)
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			t.Fatal(err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || uint32(ace.Mask) != sandboxTokenRights {
			continue
		}
		if strings.HasPrefix((*windows.SID)(unsafe.Pointer(&ace.SidStart)).String(), "S-1-5-21-") {
			jobEntries++
		}
	}
	return sd.String(), jobEntries
}

// The run's own token is opened to its per-job SID before the process runs.
func TestSandboxedWindowsTokenIsOpenedToTheRunBeforeItStarts(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	prep, _, err := prepareSandboxedRun(ctx, scriptSpec{Shell: "cmd", Script: "exit 0", Mode: protocol.ExecSandboxed})
	if err != nil {
		t.Fatal(err)
	}
	defer prep.cleanup()
	if err := prep.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	before, n := processTokenDACL(t, prep.cmd.Process.Pid)
	t.Logf("token DACL before: %s", before)
	if n != 0 {
		t.Errorf("the token already had %d entries for a per-job SID", n)
	}
	if err := prep.afterStart(); err != nil {
		_ = prep.cmd.Process.Kill()
		_ = prep.cmd.Wait()
		t.Fatal(err)
	}
	after, n := processTokenDACL(t, prep.cmd.Process.Pid)
	t.Logf("token DACL after: %s", after)
	if n != 1 {
		t.Errorf("the token has %d entries for the per-job SID with rights %#x, want 1", n, uint32(sandboxTokenRights))
	}
	if err := prep.cont.attach(prep.cmd.Process); err != nil {
		_ = prep.cmd.Process.Kill()
		t.Error(err)
	}
	if err := prep.cmd.Wait(); err != nil {
		t.Errorf("the run did not end cleanly: %v", err)
	}
}

// A sandboxed run can read its own token but cannot adjust it.
func TestSandboxedWindowsRunReadsButCannotAdjustItsToken(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	const script = `function probe($name, $access) {
  try { $id = [System.Security.Principal.WindowsIdentity]::GetCurrent([System.Security.Principal.TokenAccessLevels]$access); Write-Output ($name + "=ALLOWED " + $id.User.Value) } catch { Write-Output ($name + "=DENIED " + $_.Exception.Message) }
}
probe 'QUERY' 'Query'
probe 'ADJUST' 'Query, AdjustDefault'`
	code, stdout, stderr := runScriptSpec(ctx, scriptSpec{Shell: "powershell", Script: script, Mode: protocol.ExecSandboxed})
	if code != 0 || !strings.Contains(stdout, "QUERY=ALLOWED S-1-5-") {
		t.Errorf("the run cannot read its own token: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "ADJUST=DENIED") {
		t.Errorf("the run can adjust its own token: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}
