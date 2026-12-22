//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/p1ngu/rmm/internal/protocol"
)

// A sandboxed run keeps the agent's user, SYSTEM for the installed service, on
// a restricted token. A Windows service that starts programs for its callers
// must not take the run for that user. Each route is asked to write a file only
// SYSTEM and Administrators may create; the elevated run is the control and
// must succeed through every route.
func TestSandboxedWindowsRunCannotStartProgramsThroughServices(t *testing.T) {
	dir := t.TempDir()
	if err := restrictAgentDir(dir); err != nil {
		t.Fatal(err)
	}
	marker := func(route, mode string) string { return filepath.Join(dir, route+"-"+mode+".txt") }

	// ask runs the script that tries every route and returns what it printed.
	ask := func(mode string) map[string]string {
		name := fmt.Sprintf("OpenRMMSandboxTest-%s-%d", mode, os.Getpid())
		t.Cleanup(func() {
			for _, task := range []string{name, name + "-self"} {
				_ = exec.Command("schtasks.exe", "/delete", "/tn", task, "/f").Run()
			}
			_ = exec.Command("sc.exe", "delete", name).Run()
		})
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		code, stdout, stderr := runScriptSpec(ctx, scriptSpec{
			Shell: "powershell",
			Script: fmt.Sprintf(`$n = '%s'
$null = schtasks.exe /create /tn $n /tr 'cmd.exe /c echo x> %s' /sc once /st 23:59 /ru SYSTEM /f 2>&1
Write-Output "TASK_CREATE=$LASTEXITCODE"
$null = schtasks.exe /run /tn $n 2>&1
Write-Output "TASK_RUN=$LASTEXITCODE"
$null = schtasks.exe /create /tn "$n-self" /tr 'cmd.exe /c echo x> %s' /sc once /st 23:59 /f 2>&1
Write-Output "SELFTASK_CREATE=$LASTEXITCODE"
$null = schtasks.exe /run /tn "$n-self" 2>&1
Write-Output "SELFTASK_RUN=$LASTEXITCODE"
$null = sc.exe create $n binPath= 'cmd.exe /c echo x> %s' type= own start= demand 2>&1
Write-Output "SERVICE_CREATE=$LASTEXITCODE"
$null = sc.exe start $n 2>&1
Write-Output "SERVICE_START=$LASTEXITCODE"
try {
  $r = ([wmiclass]'\\.\root\cimv2:Win32_Process').Create('cmd.exe /c echo x> %s & powershell.exe -NoProfile -Command Start-Sleep 60')
  Write-Output ("WMI_CREATE=" + $r.ReturnValue)
  Write-Output ("WMI_PID=" + $r.ProcessId)
} catch { Write-Output ("WMI_CREATE=" + $_.Exception.Message) }
exit 0`, name, marker("task", mode), marker("selftask", mode), marker("service", mode), marker("wmi", mode)),
			Mode: mode,
		})
		t.Logf("%s: code=%d stdout=%q stderr=%q", mode, code, stdout, stderr)
		vals := map[string]string{}
		for _, line := range strings.Split(stdout, "\n") {
			if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
				vals[k] = v
			}
		}
		if code != 0 || vals["TASK_CREATE"] == "" || vals["SERVICE_CREATE"] == "" || vals["WMI_CREATE"] == "" {
			t.Fatalf("the %s script did not try every route: code=%d stdout=%q stderr=%q", mode, code, stdout, stderr)
		}
		return vals
	}
	// endWMI ends what the WMI route started and reports whether it outlived the
	// run that asked for it.
	endWMI := func(vals map[string]string) bool {
		pid, err := strconv.ParseUint(vals["WMI_PID"], 10, 32)
		if err != nil || pid == 0 {
			return false
		}
		h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(pid))
		if err != nil {
			return false
		}
		defer windows.CloseHandle(h)
		ev, _ := windows.WaitForSingleObject(h, 0)
		_ = exec.Command("taskkill.exe", "/f", "/t", "/pid", strconv.FormatUint(pid, 10)).Run()
		return ev == uint32(windows.WAIT_TIMEOUT)
	}
	exists := func(path string) bool {
		_, err := os.Stat(path)
		return err == nil
	}

	outlived := endWMI(ask(protocol.ExecSandboxed))

	control := ask(protocol.ExecElevated)
	deadline := time.Now().Add(20 * time.Second)
	for _, route := range []string{"task", "service", "wmi"} {
		for !exists(marker(route, protocol.ExecElevated)) && time.Now().Before(deadline) {
			time.Sleep(200 * time.Millisecond)
		}
		if !exists(marker(route, protocol.ExecElevated)) {
			t.Errorf("control: an elevated script did not write its file through the %s route", route)
		}
	}
	endWMI(control)

	// Checked last, so a slow service has had the control's time as well.
	for _, route := range []string{"task", "selftask", "service", "wmi"} {
		if exists(marker(route, protocol.ExecSandboxed)) {
			t.Errorf("a sandboxed script wrote a protected file through the %s route", route)
		}
	}
	if outlived {
		t.Error("a program a sandboxed script started through WMI was still running when the script had ended")
	}
}
