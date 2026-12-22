//go:build windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/p1ngu/rmm/internal/protocol"
)

// Temporary diagnostic, deleted with the fix it prepares. As SYSTEM the same
// PowerShell script takes 0.3 seconds elevated and about 20 sandboxed. This
// times one-line scripts that change one thing at a time: whether a cmdlet is
// looked up at all, which modules PowerShell can see, and whether it has the
// cache of what they contain. It never fails.
func TestDiagnosticSandboxPowerShellStartTimeAsSystem(t *testing.T) {
	if !runningAsLocalSystem() {
		t.Skip("diagnostic for the agent running as SYSTEM")
	}
	run := func(label, mode, script string, env ...string) {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		start := time.Now()
		code, stdout, stderr := runScriptSpec(ctx, scriptSpec{Shell: "powershell", Script: script, Mode: mode, Env: env})
		t.Logf("%6.2fs %-52s exit %d out=%q err=%q", time.Since(start).Seconds(), label, code, strings.TrimSpace(stdout), strings.TrimSpace(stderr))
	}
	const cmdlet = `Write-Output 'x'`

	cache := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "Windows", "PowerShell", "ModuleAnalysisCache")
	data, err := os.ReadFile(cache)
	t.Logf("module cache of the agent's account: %s, %d bytes, %v", cache, len(data), err)

	run("elevated", protocol.ExecElevated, cmdlet)
	run("elevated, module cache off", protocol.ExecElevated, cmdlet, "PSModuleAnalysisCachePath=nul")
	run("sandboxed, no cmdlet", protocol.ExecSandboxed, `[Console]::Out.WriteLine('x')`)
	run("sandboxed", protocol.ExecSandboxed, cmdlet)
	run("sandboxed, Windows' own modules only", protocol.ExecSandboxed, cmdlet,
		"PSModulePath="+filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "Modules"))

	if len(data) > 0 {
		// ProgramData lets Users read, so the sandbox can open the copy.
		dir, err := os.MkdirTemp(os.Getenv("ProgramData"), "openrmm-diag-*")
		if err != nil {
			t.Logf("copy of the cache: %v", err)
			return
		}
		defer os.RemoveAll(dir)
		copied := filepath.Join(dir, "ModuleAnalysisCache")
		if err := os.WriteFile(copied, data, 0o644); err != nil {
			t.Logf("copy of the cache: %v", err)
			return
		}
		run("sandboxed, copy of the agent account's cache", protocol.ExecSandboxed, cmdlet, "PSModuleAnalysisCachePath="+copied)
	}
	run("elevated, what PowerShell can see", protocol.ExecElevated,
		`foreach ($p in $env:PSModulePath -split ';') { if ($p) { $n = @(Get-ChildItem -LiteralPath $p -Directory -ErrorAction SilentlyContinue).Count; Write-Output ("$n modules in $p") } }`)
}
