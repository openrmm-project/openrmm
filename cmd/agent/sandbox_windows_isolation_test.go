//go:build windows

package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/p1ngu/rmm/internal/protocol"
)

// The temporary folder a sandboxed run is given is its job directory, by the
// environment and by the call .NET makes. For SYSTEM the two differ: Windows
// ignores TEMP there and reads SystemTemp.
func TestSandboxedWindowsTemporaryFolderIsTheJobDirectory(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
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

// Two runs at the same time share the agent's user and the fixed restricting
// SIDs. Neither may open or end the other's process.
func TestSandboxedWindowsRunsCannotOpenOneAnother(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	victim, _, err := prepareSandboxedRun(ctx, scriptSpec{Shell: "cmd", Script: "ping -n 80 127.0.0.1 >nul", Mode: protocol.ExecSandboxed})
	if err != nil {
		t.Fatal(err)
	}
	defer victim.cleanup()
	if err := victim.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = victim.cmd.Process.Kill()
		_ = victim.cmd.Wait()
	}()
	if err := victim.cont.attach(victim.cmd.Process); err != nil {
		t.Fatal(err)
	}
	pid := victim.cmd.Process.Pid
	running := func() bool {
		h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
		if err != nil {
			t.Fatalf("open the first run's process: %v", err)
		}
		defer windows.CloseHandle(h)
		ev, _ := windows.WaitForSingleObject(h, 0)
		return ev == uint32(windows.WAIT_TIMEOUT)
	}
	if !running() {
		t.Fatal("the first run ended before the second started")
	}

	// OWN is the control: the same calls work on a process of the run itself.
	code, stdout, stderr := runScriptSpec(ctx, scriptSpec{
		Shell: "powershell",
		Script: fmt.Sprintf(`function probe($name, $id) {
  try { $null = [System.Diagnostics.Process]::GetProcessById($id).get_Handle(); Write-Output ($name + "_OPEN=ALLOWED") } catch { Write-Output ($name + "_OPEN=DENIED " + $_.Exception.Message) }
  try { Stop-Process -Id $id -Force -ErrorAction Stop; Write-Output ($name + "_KILL=ALLOWED") } catch { Write-Output ($name + "_KILL=DENIED " + $_.Exception.Message) }
}
$own = Start-Process -FilePath 'cmd.exe' -ArgumentList '/c ping -n 60 127.0.0.1 >nul' -WindowStyle Hidden -PassThru
probe 'OWN' $own.Id
probe 'OTHER' %d`, pid),
		Mode: protocol.ExecSandboxed,
	})
	if code != 0 || !strings.Contains(stdout, "OWN_OPEN=ALLOWED") || !strings.Contains(stdout, "OWN_KILL=ALLOWED") {
		t.Fatalf("the run cannot open its own child: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "OTHER_OPEN=DENIED") || !strings.Contains(stdout, "OTHER_KILL=DENIED") {
		t.Errorf("a sandboxed run opened another run's process: stdout=%q stderr=%q", stdout, stderr)
	}
	if !running() {
		t.Error("a sandboxed run ended another run's process")
	}
}
