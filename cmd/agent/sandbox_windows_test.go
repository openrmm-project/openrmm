//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/p1ngu/rmm/internal/protocol"
)

func TestSandboxedWindowsEnvironmentAndTemporaryFolder(t *testing.T) {
	t.Setenv("RMM_ENROLL_TOKEN", "canary-win-enroll-999")
	t.Setenv("RMM_AGENT_TOKEN", "canary-win-agent-999")

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	// Verify sanitized RMM_* env, writable isolated TEMP directory, and that TEMP
	// is wiped after exit. For the Low Integrity token, see
	// TestSandboxedWindowsRunIsLowIntegrity.
	ps := `
$ErrorActionPreference = 'Stop'
Write-Output ("TEMP=" + $env:TEMP)
Write-Output ("ENROLL=" + $(if ($env:RMM_ENROLL_TOKEN) { $env:RMM_ENROLL_TOKEN } else { 'unset' }))
Write-Output ("PARAM=" + $(if ($env:OPENRMM_PARAM_TAG) { $env:OPENRMM_PARAM_TAG } else { 'unset' }))
Set-Content -Path (Join-Path $env:TEMP 'work.txt') -Value 'ok'
Write-Output ("WRITE_OK=" + (Test-Path (Join-Path $env:TEMP 'work.txt')))
`
	code, stdout, stderr := runScriptSpec(ctx, scriptSpec{
		Shell:  "powershell",
		Script: ps,
		Mode:   protocol.ExecSandboxed,
		Env:    []string{"OPENRMM_PARAM_TAG=alpha"},
	})
	if code != 0 {
		t.Fatalf("sandboxed powershell failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	vals := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(stdout), "\n") {
		line = strings.TrimSpace(line)
		if k, v, ok := strings.Cut(line, "="); ok {
			vals[k] = v
		}
	}
	if vals["ENROLL"] != "unset" {
		t.Errorf("RMM_ENROLL_TOKEN leaked into sandboxed env: %+v", vals)
	}
	if vals["PARAM"] != "alpha" {
		t.Errorf("allowed param did not reach sandboxed worker: %+v", vals)
	}
	if vals["WRITE_OK"] != "True" {
		t.Errorf("sandboxed worker could not write to its own isolated TEMP: %+v", vals)
	}
	if tmpDir := vals["TEMP"]; tmpDir != "" {
		if _, err := os.Stat(tmpDir); !os.IsNotExist(err) {
			t.Errorf("isolated Windows job temp dir %q still exists after exit", tmpDir)
		}
	}
}

// integrityOf returns the SID of a token's integrity level.
func integrityOf(t *testing.T, token windows.Token) string {
	t.Helper()
	var n uint32
	_ = windows.GetTokenInformation(token, windows.TokenIntegrityLevel, nil, 0, &n)
	if n == 0 {
		t.Fatal("the integrity level of the token cannot be read")
	}
	buf := make([]uint64, n/8+1) // aligned for the pointer it starts with
	if err := windows.GetTokenInformation(token, windows.TokenIntegrityLevel, (*byte)(unsafe.Pointer(&buf[0])), n, &n); err != nil {
		t.Fatal(err)
	}
	level := (*windows.Tokenmandatorylabel)(unsafe.Pointer(&buf[0])).Label.Sid.String()
	runtime.KeepAlive(buf)
	return level
}

// A run is Low Integrity: it writes nowhere that is not Low too, whatever the
// permissions say. The controls are an elevated script, and a folder that differs
// in its level alone.
func TestSandboxedWindowsRunIsLowIntegrity(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if level := integrityOf(t, tokenOfHeldRun(t, ctx)); level != lowIntegritySIDText {
		t.Errorf("the integrity level of a run is %s, want %s", level, lowIntegritySIDText)
	}

	base, err := windowsSandboxBase(testUserSID(t))
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(base, "openrmm-test-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	setTestSecurity(t, root, "D:P(A;OICI;FA;;;WD)")
	usual, low := filepath.Join(root, "usual"), filepath.Join(root, "low")
	for _, dir := range []string{usual, low} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	label, err := windows.SecurityDescriptorFromString("S:(ML;OICI;NW;;;LW)")
	if err != nil {
		t.Fatal(err)
	}
	sacl, _, err := label.SACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(low, windows.SE_FILE_OBJECT, windows.LABEL_SECURITY_INFORMATION, nil, nil, nil, sacl); err != nil {
		t.Fatal(err)
	}
	runtime.KeepAlive(label)

	for _, mode := range []string{protocol.ExecElevated, protocol.ExecSandboxed} {
		code, stdout, stderr := runScriptSpec(ctx, scriptSpec{
			Shell: "powershell",
			Mode:  mode,
			Script: fmt.Sprintf(`foreach ($dir in '%s', '%s') {
  $name = Split-Path -Leaf $dir
  try { [System.IO.File]::WriteAllText((Join-Path $dir '%s.txt'), 'x'); Write-Output ($name + '=done') } catch { Write-Output ($name + '=' + $_.Exception.InnerException.GetType().Name) }
}
exit 0`, usual, low, mode),
		})
		want := "usual=done"
		if mode == protocol.ExecSandboxed {
			want = "usual=UnauthorizedAccessException"
		}
		if code != 0 || !strings.Contains(stdout, want) || !strings.Contains(stdout, "low=done") {
			t.Errorf("%s: want %s and low=done: code=%d stdout=%q stderr=%q", mode, want, code, stdout, stderr)
		}
	}
}

func TestSandboxedWindowsStateDirDenialAndSystemWriteDenial(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	// Create a state directory protected with the exact production stateDirSDDL
	// (SYSTEM + Administrators only) and verify the restricted Low Integrity
	// worker cannot read it even when spawned by an elevated / SYSTEM agent.
	stateDir := filepath.Join(t.TempDir(), "rmm-agent")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	secretFile := filepath.Join(stateDir, "state.json")
	if err := os.WriteFile(secretFile, []byte(`{"token":"win-secret-token"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := restrictAgentDir(stateDir); err != nil {
		t.Fatal(err)
	}
	// The control: the agent's own rights do read it.
	if code, stdout, stderr := runScriptSpec(ctx, scriptSpec{
		Shell:  "powershell",
		Script: "Get-Content -LiteralPath '" + strings.ReplaceAll(secretFile, "'", "''") + "'",
		Mode:   protocol.ExecElevated,
	}); code != 0 || !strings.Contains(stdout, "win-secret-token") {
		t.Fatalf("control: an elevated script cannot read the file: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	ps := `
$readDenied = $false
try {
  $null = Get-Content -LiteralPath '` + strings.ReplaceAll(secretFile, "'", "''") + `' -ErrorAction Stop
} catch {
  $readDenied = $true
}
$sysWriteDenied = $false
try {
  Set-Content -LiteralPath 'C:\Windows\System32\openrmm-sandbox-probe.tmp' -Value 'x' -ErrorAction Stop
} catch {
  $sysWriteDenied = $true
}
Write-Output ("READ_DENIED=" + $readDenied)
Write-Output ("SYS_WRITE_DENIED=" + $sysWriteDenied)
`
	code, stdout, stderr := runScriptSpec(ctx, scriptSpec{
		Shell:  "powershell",
		Script: ps,
		Mode:   protocol.ExecSandboxed,
	})
	if code != 0 {
		t.Fatalf("sandboxed probe failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "READ_DENIED=True") {
		t.Errorf("sandboxed worker read protected state.json: %q", stdout)
	}
	if !strings.Contains(stdout, "SYS_WRITE_DENIED=True") {
		t.Errorf("sandboxed worker wrote to System32: %q", stdout)
	}
}

func TestSandboxedWindowsConstrainedLanguageAndOrphanKill(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()

	// Security regression: ConstrainedLanguageMode refuses to create objects of
	// arbitrary .NET types (reading a static property is still allowed, so the
	// probe creates an object instead). The probe prints its own marker so the
	// result does not depend on how the shell maps errors to an exit code.
	const typeProbe = `try { $null = New-Object System.Net.WebClient -ErrorAction Stop; Write-Output "TYPE_ALLOWED" } catch { Write-Output "TYPE_BLOCKED"; Write-Output ("WHY=" + $_.FullyQualifiedErrorId + ": " + $_.Exception.Message); Write-Output ("LANG=" + $ExecutionContext.SessionState.LanguageMode) }`
	code, stdout, stderr := runScriptSpec(ctx, scriptSpec{
		Shell:               "powershell",
		Script:              `Write-Output ("MODE=" + $ExecutionContext.SessionState.LanguageMode); ` + typeProbe,
		Mode:                protocol.ExecSandboxed,
		ConstrainedLanguage: true,
	})
	if !strings.Contains(stdout, "MODE=ConstrainedLanguage") {
		t.Errorf("expected ConstrainedLanguage mode, got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "TYPE_BLOCKED") || strings.Contains(stdout, "TYPE_ALLOWED") {
		t.Errorf("arbitrary .NET type creation was not refused under ConstrainedLanguageMode: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	// Control: the same probe without the opt-in is allowed, so the refusal
	// above comes from the language mode and not from the sandbox itself.
	code, stdout, stderr = runScriptSpec(ctx, scriptSpec{
		Shell:  "powershell",
		Script: typeProbe,
		Mode:   protocol.ExecSandboxed,
	})
	if code != 0 || !strings.Contains(stdout, "TYPE_ALLOWED") {
		t.Errorf("type probe without ConstrainedLanguage should succeed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	// Legitimate control: basic cmdlet succeeds under ConstrainedLanguageMode.
	code, stdout, stderr = runScriptSpec(ctx, scriptSpec{
		Shell:               "powershell",
		Script:              `Write-Output "CLM_OK"`,
		Mode:                protocol.ExecSandboxed,
		ConstrainedLanguage: true,
	})
	if code != 0 || !strings.Contains(stdout, "CLM_OK") {
		t.Fatalf("ConstrainedLanguage control failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	// Security regression: orphan child process spawned by a sandboxed script
	// is terminated when the Job Object closes on exit.
	code, stdout, stderr = runScriptSpec(ctx, scriptSpec{
		Shell: "powershell",
		Script: `$p = Start-Process -FilePath 'powershell.exe' -ArgumentList '-NoProfile -NonInteractive -Command Start-Sleep -Seconds 120' -NoNewWindow -PassThru
Start-Sleep -Seconds 1
if ($p.HasExited) { Write-Output ('EXITED ' + $p.ExitCode) } else { Write-Output $p.Id }`,
		Mode: protocol.ExecSandboxed,
	})
	if code != 0 {
		t.Fatalf("sandboxed orphan spawn failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(stdout))
	if err != nil || pid <= 0 {
		t.Fatalf("the child was not running when the script ended: stdout=%q stderr=%q", stdout, stderr)
	}
	time.Sleep(300 * time.Millisecond)
	if h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid)); err == nil {
		var exitCode uint32
		_ = windows.GetExitCodeProcess(h, &exitCode)
		_ = windows.CloseHandle(h)
		if exitCode == 259 { // STILL_ACTIVE
			t.Fatalf("orphan Windows pid %d survived sandboxed Job Object close", pid)
		}
	}
}

// A sandboxed PowerShell must run its first command. .NET lists every folder on
// the way to the current directory when it expands a short name, so the
// directories above the job directory have to be listable by the restricted
// token; they were not under a profile temp directory (RUNNER~1), and the
// worker failed with "access denied" on its own working directory.
func TestSandboxedWindowsCommandsResolveFromTheJobDirectory(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	code, stdout, stderr := runScriptSpec(ctx, scriptSpec{
		Shell: "powershell",
		Script: `Write-Output "first-command-ok"
$null = (& whoami)
Write-Output ("CWD=" + [System.Environment]::CurrentDirectory)`,
		Mode: protocol.ExecSandboxed,
	})
	if code != 0 || stderr != "" || !strings.Contains(stdout, "first-command-ok") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	base, err := windowsSandboxBase(tu.User.Sid.String())
	if err != nil {
		t.Fatalf("sandbox base: %v", err)
	}
	var cwd string
	for _, line := range strings.Split(stdout, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "CWD="); ok {
			cwd = v
		}
	}
	if !strings.HasPrefix(strings.ToLower(cwd), strings.ToLower(base)) {
		t.Errorf("the job ran in %q, outside the sandbox base %q", cwd, base)
	}
}
