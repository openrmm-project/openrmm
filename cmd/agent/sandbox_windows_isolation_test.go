//go:build windows

package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/p1ngu/rmm/internal/protocol"
)

// The temporary folder a sandboxed run is given is its job directory, by the
// environment and by the call .NET makes. Windows PowerShell writes a test script
// there when it starts, to see whether a policy blocks scripts, and stays in
// ConstrainedLanguage if it cannot. For a program that runs as SYSTEM the two
// differ: Windows ignores TEMP there.
func TestSandboxedWindowsTemporaryFolderIsTheJobDirectory(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	code, stdout, stderr := runScriptSpec(ctx, scriptSpec{
		Shell: "powershell",
		Script: `Write-Output ("LANG=" + $ExecutionContext.SessionState.LanguageMode)
Write-Output ("ENV=" + $env:TEMP)
Write-Output ("NET=" + [System.IO.Path]::GetTempPath())
$f = [System.IO.Path]::GetTempFileName()
Set-Content -LiteralPath $f -Value 'ok' -ErrorAction Stop
Write-Output ("FILE=" + (Get-Content -LiteralPath $f))`,
		Mode: protocol.ExecSandboxed,
	})
	vals := map[string]string{}
	for _, line := range strings.Split(stdout, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			vals[k] = v
		}
	}
	if code != 0 || vals["LANG"] != "FullLanguage" {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if vals["ENV"] == "" || !strings.EqualFold(filepath.Clean(vals["ENV"]), filepath.Clean(vals["NET"])) {
		t.Errorf("TEMP is %q but .NET uses %q", vals["ENV"], vals["NET"])
	}
	if vals["FILE"] != "ok" {
		t.Errorf("the run could not use its temporary folder: stdout=%q stderr=%q", stdout, stderr)
	}
}

// startHeldRun starts a sandboxed cmd that waits for a line on an input that
// stays open, and returns its process id and a check that it still runs. prepare,
// if given, may change the run before it starts.
func startHeldRun(t *testing.T, ctx context.Context, prepare func(*preparedScript)) (pid int, mustRun func(when string)) {
	t.Helper()
	in, hold, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hold.Close(); in.Close() })
	run, _, err := prepareSandboxedRun(ctx, scriptSpec{Shell: "cmd", Script: "set /p x=", Mode: protocol.ExecSandboxed})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(run.cleanup)
	if prepare != nil {
		prepare(run)
	}
	run.cmd.Stdin = in
	if err := run.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = run.cmd.Process.Kill()
		_ = run.cmd.Wait()
	})
	if err := run.cont.attach(run.cmd.Process); err != nil {
		t.Fatal(err)
	}
	process, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(run.cmd.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { windows.CloseHandle(process) })
	return run.cmd.Process.Pid, func(when string) {
		t.Helper()
		if ev, _ := windows.WaitForSingleObject(process, 0); ev != uint32(windows.WAIT_TIMEOUT) {
			var code uint32
			_ = windows.GetExitCodeProcess(process, &code)
			t.Fatalf("the held run was no longer running %s (exit code %#x)", when, code)
		}
	}
}

// admitToRun opens what a run that has not started yet will create, its process
// included, to sid as well.
func admitToRun(t *testing.T, run *preparedScript, sid *windows.SID) {
	t.Helper()
	token := windows.Token(run.cmd.SysProcAttr.Token)
	var n uint32
	_ = windows.GetTokenInformation(token, windows.TokenDefaultDacl, nil, 0, &n)
	if n == 0 {
		t.Fatal("the run's default permissions cannot be read")
	}
	buf := make([]uint64, n/8+1) // aligned for the pointer it starts with
	if err := windows.GetTokenInformation(token, windows.TokenDefaultDacl, (*byte)(unsafe.Pointer(&buf[0])), n, &n); err != nil {
		t.Fatal(err)
	}
	dacl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.GENERIC_ALL,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       windows.NO_INHERITANCE,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_WELL_KNOWN_GROUP,
			TrusteeValue: windows.TrusteeValueFromSID(sid),
		},
	}}, *(**windows.ACL)(unsafe.Pointer(&buf[0])))
	runtime.KeepAlive(sid)
	runtime.KeepAlive(buf)
	if err != nil {
		t.Fatal(err)
	}
	tdd := struct{ DefaultDacl *windows.ACL }{DefaultDacl: dacl}
	if err := windows.SetTokenInformation(token, windows.TokenDefaultDacl,
		(*byte)(unsafe.Pointer(&tdd)), uint32(unsafe.Sizeof(tdd))); err != nil {
		t.Fatal(err)
	}
	runtime.KeepAlive(dacl)
}

// Two runs at the same time share the agent's user and the fixed restricting
// SIDs. Neither may open or end the other's process.
func TestSandboxedWindowsRunsCannotOpenOneAnother(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	other, otherMustRun := startHeldRun(t, ctx, nil)
	// The control: a run whose objects admit everyone. The same calls must reach
	// it, or the refusals prove nothing.
	shared, sharedMustRun := startHeldRun(t, ctx, func(run *preparedScript) {
		everyone, err := windows.CreateWellKnownSid(windows.WinWorldSid)
		if err != nil {
			t.Fatal(err)
		}
		admitToRun(t, run, everyone)
	})
	// Other programs' sandboxes open their processes to RESTRICTED.
	restricted, restrictedMustRun := startHeldRun(t, ctx, func(run *preparedScript) {
		code, err := windows.CreateWellKnownSid(windows.WinRestrictedCodeSid)
		if err != nil {
			t.Fatal(err)
		}
		admitToRun(t, run, code)
	})
	time.Sleep(time.Second)
	otherMustRun("before the probe started")
	sharedMustRun("before the probe started")
	restrictedMustRun("before the probe started")

	code, stdout, stderr := runScriptSpec(ctx, scriptSpec{
		Shell: "powershell",
		Script: fmt.Sprintf(`function probe($name, $id) {
  try { $null = [System.Diagnostics.Process]::GetProcessById($id).get_Handle(); Write-Output ($name + "_OPEN=ALLOWED") } catch { Write-Output ($name + "_OPEN=DENIED " + $_.Exception.Message) }
  try { Stop-Process -Id $id -Force -ErrorAction Stop; Write-Output ($name + "_KILL=ALLOWED") } catch { Write-Output ($name + "_KILL=DENIED " + $_.Exception.Message) }
}
probe 'SHARED' %d
probe 'RESTRICTED' %d
probe 'OTHER' %d`, shared, restricted, other),
		Mode: protocol.ExecSandboxed,
	})
	t.Logf("probe: %s", stdout)
	if code != 0 || !strings.Contains(stdout, "SHARED_OPEN=ALLOWED") || !strings.Contains(stdout, "SHARED_KILL=ALLOWED") {
		t.Fatalf("the probe does not reach a process that admits it: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "OTHER_OPEN=DENIED") || !strings.Contains(stdout, "OTHER_KILL=DENIED") {
		t.Errorf("a sandboxed run opened another run's process: stdout=%q stderr=%q", stdout, stderr)
	}
	otherMustRun("after the probe ended")
	// An agent run by hand keeps the person's own identity, which these processes
	// admit as well, so there RESTRICTED is not what decides.
	if runningAsLocalSystem() {
		if !strings.Contains(stdout, "RESTRICTED_OPEN=DENIED") || !strings.Contains(stdout, "RESTRICTED_KILL=DENIED") {
			t.Errorf("a sandboxed run opened a process that admits RESTRICTED: stdout=%q stderr=%q", stdout, stderr)
		}
		restrictedMustRun("after the probe ended")
	}
}

// A run may fill its directory but not change who else gets in, and a folder it
// creates closed to the agent goes with the run all the same.
func TestSandboxedWindowsRunCannotKeepItsDirectory(t *testing.T) {
	if !runningAsLocalSystem() {
		t.Skip("needs the agent running as LocalSystem, as installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	code, stdout, stderr := runScriptSpec(ctx, scriptSpec{
		Shell: "powershell",
		Mode:  protocol.ExecSandboxed,
		Script: `Write-Output ("DIR=" + $env:TEMP)
$null = & icacls.exe $env:TEMP 2>&1
Write-Output ("READ=" + $LASTEXITCODE)
$null = & icacls.exe $env:TEMP /grant '*S-1-1-0:(OI)(CI)F' 2>&1
Write-Output ("CHANGE=" + $LASTEXITCODE)
$closed = New-Object System.Security.AccessControl.DirectorySecurity
$closed.SetSecurityDescriptorSddlForm('D:P(D;OICI;FA;;;SY)(A;OICI;FA;;;WD)')
$folder = Join-Path $env:TEMP 'closed'
$null = [System.IO.Directory]::CreateDirectory($folder, $closed)
Set-Content -LiteralPath (Join-Path $folder 'file') -Value 'kept' -ErrorAction Stop
Write-Output ("FILE=" + (Get-Content -LiteralPath (Join-Path $folder 'file')))`,
	})
	vals := map[string]string{}
	for _, line := range strings.Split(stdout, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			vals[k] = v
		}
	}
	if code != 0 || vals["DIR"] == "" || vals["READ"] != "0" || vals["FILE"] != "kept" {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if vals["CHANGE"] == "0" {
		t.Error("the run changed the permissions of its directory")
	}
	if _, err := os.Lstat(vals["DIR"]); !os.IsNotExist(err) {
		t.Errorf("the directory of a finished run is still there: %v", err)
	}
}

// privateFolder is what Python passes for a temporary folder (os.mkdir with mode
// 0o700): closed to everyone but SYSTEM, Administrators and the owner.
const privateFolder = "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;OW)"

// A run may create a folder for its owner alone, and is that owner. Windows
// refuses such a folder below one that limits what an owner may do.
func TestSandboxedWindowsRunMayCreateAPrivateFolder(t *testing.T) {
	if !runningAsLocalSystem() {
		t.Skip("needs the agent running as LocalSystem, as installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	t.Run("powershell", func(t *testing.T) {
		code, stdout, stderr := runScriptSpec(ctx, scriptSpec{
			Shell: "powershell",
			Mode:  protocol.ExecSandboxed,
			Script: `$private = New-Object System.Security.AccessControl.DirectorySecurity
$private.SetSecurityDescriptorSddlForm('` + privateFolder + `')
$folder = Join-Path $env:TEMP 'private'
$null = [System.IO.Directory]::CreateDirectory($folder, $private)
Set-Content -LiteralPath (Join-Path $folder 'file') -Value 'kept' -ErrorAction Stop
Write-Output ("LISTED=" + @(Get-ChildItem -LiteralPath $folder -ErrorAction Stop).Count)
Write-Output ("FILE=" + (Get-Content -LiteralPath (Join-Path $folder 'file')))`,
		})
		if code != 0 || !strings.Contains(stdout, "LISTED=1") || !strings.Contains(stdout, "FILE=kept") {
			t.Errorf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})
	t.Run("python", func(t *testing.T) {
		run := func(script string) (int, string, string) {
			return runScriptSpec(ctx, scriptSpec{Shell: "python", Mode: protocol.ExecSandboxed, Script: script})
		}
		if code, stdout, stderr := run("import sys\nprint('VERSION', sys.version)"); code != 0 {
			t.Skipf("no Python that starts in the sandbox: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		} else {
			t.Log(stdout)
		}
		code, stdout, stderr := run(`import os, tempfile
with tempfile.TemporaryDirectory() as folder:
    with open(os.path.join(folder, 'file'), 'w') as f:
        f.write('kept')
    print('LISTED=%d' % len(os.listdir(folder)))
    print('FILE=' + open(os.path.join(folder, 'file')).read())
print('LEFT=%s' % os.path.exists(folder))`)
		if code != 0 || !strings.Contains(stdout, "LISTED=1") || !strings.Contains(stdout, "FILE=kept") || !strings.Contains(stdout, "LEFT=False") {
			t.Errorf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})
}

// A sandboxed run on Windows keeps the network, whoever the agent runs as. The
// elevated run is the control.
func TestSandboxedWindowsRunReachesTheNetwork(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte("hello\n"))
			_ = c.Close()
		}
	}()
	script := fmt.Sprintf(`$c = New-Object System.Net.Sockets.TcpClient
$c.Connect('127.0.0.1', %d)
Write-Output ("GOT=" + (New-Object System.IO.StreamReader($c.GetStream())).ReadLine())`, ln.Addr().(*net.TCPAddr).Port)
	for _, mode := range []string{protocol.ExecElevated, protocol.ExecSandboxed} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			code, stdout, stderr := runScriptSpec(ctx, scriptSpec{Shell: "powershell", Script: script, Mode: mode})
			if code != 0 || !strings.Contains(stdout, "GOT=hello") {
				t.Errorf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
			}
		})
	}
}
