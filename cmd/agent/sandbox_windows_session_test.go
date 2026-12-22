//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/p1ngu/rmm/internal/protocol"
)

// logonSessionOf returns the logon session a token belongs to
// (TOKEN_STATISTICS.AuthenticationId).
func logonSessionOf(t *testing.T, token windows.Token) windows.LUID {
	t.Helper()
	var stats struct {
		TokenID, AuthenticationID windows.LUID
		Rest                      [40]byte
	}
	var n uint32
	if err := windows.GetTokenInformation(token, windows.TokenStatistics, (*byte)(unsafe.Pointer(&stats)), uint32(unsafe.Sizeof(stats)), &n); err != nil {
		t.Fatal(err)
	}
	return stats.AuthenticationID
}

// The logon session decides who a program is on the network and which network
// connections it shares. A run of the installed agent has one of its own.
func TestSandboxedWindowsRunHasItsOwnLogonSession(t *testing.T) {
	if !runningAsLocalSystem() {
		t.Skip("needs the agent running as LocalSystem, as installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	session := func() windows.LUID {
		pid, mustRun := startHeldRun(t, ctx, nil)
		mustRun("when its session was read")
		process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(process)
		var token windows.Token
		if err := windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token); err != nil {
			t.Fatal(err)
		}
		defer token.Close()
		return logonSessionOf(t, token)
	}
	agent, first, second := logonSessionOf(t, windows.GetCurrentProcessToken()), session(), session()
	if first == agent || second == agent {
		t.Errorf("a run is in the agent's logon session %+v: %+v, %+v", agent, first, second)
	}
	if first == second {
		t.Errorf("two runs share the logon session %+v", first)
	}
}

// Reaching this same computer by a network name gives a sandboxed run nothing
// it does not have by the local path. The elevated run is the control: where it
// cannot use a name either, the computer does not share files that way and the
// name proves nothing.
func TestSandboxedWindowsRunGainsNothingByNetworkName(t *testing.T) {
	dir := t.TempDir()
	if err := restrictAgentDir(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "known.txt"), []byte("known"), 0o600); err != nil {
		t.Fatal(err)
	}
	volume := filepath.VolumeName(dir)
	if len(volume) != 2 {
		t.Skipf("no drive letter in %s", dir)
	}
	try := func(host, mode string) map[string]string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		share := `\\` + host + `\` + volume[:1] + `$` + strings.TrimPrefix(dir, volume)
		code, stdout, stderr := runScriptSpec(ctx, scriptSpec{Shell: "powershell", Mode: mode, Script: fmt.Sprintf(`$d = '%s'
try { Write-Output ('READ=' + [IO.File]::ReadAllText($d + '\known.txt')) } catch { Write-Output ('READ=no: ' + $_.Exception.InnerException.Message) }
try { [IO.File]::WriteAllText($d + '\%s.txt', 'x'); Write-Output 'WRITE=done' } catch { Write-Output ('WRITE=no: ' + $_.Exception.InnerException.Message) }
$null = sc.exe '\\%s' qc OpenRMMNoSuchService
Write-Output "SERVICES=$LASTEXITCODE"
exit 0`, share, mode, host)})
		vals := map[string]string{}
		for _, line := range strings.Split(stdout, "\n") {
			if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
				vals[k] = v
			}
		}
		t.Logf("%s at %s: %v", mode, host, vals)
		if code != 0 || vals["READ"] == "" || vals["WRITE"] == "" || vals["SERVICES"] == "" {
			t.Fatalf("the %s script did not try everything: code=%d stdout=%q stderr=%q", mode, code, stdout, stderr)
		}
		return vals
	}
	for _, host := range []string{"localhost", "127.0.0.1", os.Getenv("COMPUTERNAME")} {
		if host == "" {
			continue
		}
		// The sandboxed run first: a connection the control opens could serve it.
		run := try(host, protocol.ExecSandboxed)
		control := try(host, protocol.ExecElevated)
		if control["READ"] == "known" && run["READ"] == "known" {
			t.Errorf("a sandboxed script read a protected file through %s", host)
		}
		if control["WRITE"] == "done" && run["WRITE"] == "done" {
			t.Errorf("a sandboxed script wrote a protected file through %s", host)
		}
		// 1060: the service manager let the caller in and has no such service.
		if control["SERVICES"] == "1060" && run["SERVICES"] == "1060" {
			t.Errorf("a sandboxed script reached the service manager through %s", host)
		}
	}
}

// Which window station and desktop a sandboxed run is on, for the record: they
// follow the logon session, and what may be granted on them depends on whether
// other programs use them too.
func TestSandboxedWindowsRunWindowStationReport(t *testing.T) {
	for _, mode := range []string{protocol.ExecElevated, protocol.ExecSandboxed} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		code, stdout, stderr := runScriptSpec(ctx, scriptSpec{Shell: "powershell", Mode: mode, Script: `Add-Type -Namespace OpenRMM -Name Station -MemberDefinition @'
[DllImport("user32.dll")] public static extern IntPtr GetProcessWindowStation();
[DllImport("user32.dll")] public static extern IntPtr GetThreadDesktop(uint thread);
[DllImport("kernel32.dll")] public static extern uint GetCurrentThreadId();
[DllImport("user32.dll", CharSet=CharSet.Unicode)] public static extern bool GetUserObjectInformationW(IntPtr h, int what, System.Text.StringBuilder text, int size, out int needed);
public static string Of(IntPtr h) { var b = new System.Text.StringBuilder(256); int n; return GetUserObjectInformationW(h, 2, b, 512, out n) ? b.ToString() : "?"; }
'@
Write-Output ([OpenRMM.Station]::Of([OpenRMM.Station]::GetProcessWindowStation()) + '\' + [OpenRMM.Station]::Of([OpenRMM.Station]::GetThreadDesktop([OpenRMM.Station]::GetCurrentThreadId())))`})
		cancel()
		t.Logf("%s: code=%d station=%q stderr=%q", mode, code, strings.TrimSpace(stdout), stderr)
	}
}
