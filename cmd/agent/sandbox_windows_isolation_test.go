//go:build windows

package main

import (
	"context"
	"fmt"
	"net"
	"os"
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

// Two runs at the same time share the agent's user and the fixed restricting
// SIDs. Neither may open or end the other's process.
func TestSandboxedWindowsRunsCannotOpenOneAnother(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	// The first run waits for a line on an input that stays open.
	in, hold, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Close()
	defer in.Close()
	first, _, err := prepareSandboxedRun(ctx, scriptSpec{Shell: "cmd", Script: "set /p x=", Mode: protocol.ExecSandboxed})
	if err != nil {
		t.Fatal(err)
	}
	defer first.cleanup()
	first.cmd.Stdin = in
	if err := first.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = first.cmd.Process.Kill()
		_ = first.cmd.Wait()
	}()
	if err := first.cont.attach(first.cmd.Process); err != nil {
		t.Fatal(err)
	}
	pid := first.cmd.Process.Pid
	process, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(process)
	mustRun := func(when string) {
		t.Helper()
		if ev, _ := windows.WaitForSingleObject(process, 0); ev != uint32(windows.WAIT_TIMEOUT) {
			var code uint32
			_ = windows.GetExitCodeProcess(process, &code)
			t.Fatalf("the first run was no longer running %s (exit code %#x)", when, code)
		}
	}
	time.Sleep(time.Second)
	mustRun("before the second one started")

	// OWN is the control: the same calls work on a process of the run itself,
	// a PowerShell that outlives the probe.
	code, stdout, stderr := runScriptSpec(ctx, scriptSpec{
		Shell: "powershell",
		Script: fmt.Sprintf(`function probe($name, $id) {
  try { $null = [System.Diagnostics.Process]::GetProcessById($id).get_Handle(); Write-Output ($name + "_OPEN=ALLOWED") } catch { Write-Output ($name + "_OPEN=DENIED " + $_.Exception.Message) }
  try { Stop-Process -Id $id -Force -ErrorAction Stop; Write-Output ($name + "_KILL=ALLOWED") } catch { Write-Output ($name + "_KILL=DENIED " + $_.Exception.Message) }
}
$own = Start-Process -FilePath 'powershell.exe' -ArgumentList '-NoProfile -NonInteractive -Command Start-Sleep -Seconds 120' -NoNewWindow -PassThru
probe 'OWN' $own.Id
probe 'OTHER' %d`, pid),
		Mode: protocol.ExecSandboxed,
	})
	t.Logf("second run: %s", stdout)
	if code != 0 || !strings.Contains(stdout, "OWN_OPEN=ALLOWED") || !strings.Contains(stdout, "OWN_KILL=ALLOWED") {
		t.Fatalf("the run cannot open its own child: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "OTHER_OPEN=DENIED") || !strings.Contains(stdout, "OTHER_KILL=DENIED") {
		t.Errorf("a sandboxed run opened another run's process: stdout=%q stderr=%q", stdout, stderr)
	}
	mustRun("after the second one ended")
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
