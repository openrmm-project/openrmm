//go:build windows

package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/p1ngu/rmm/internal/protocol"
)

// Temporary diagnostic, deleted with the fix it prepares. A sandboxed
// PowerShell run that did not ask for ConstrainedLanguage is in it anyway when
// the agent runs as SYSTEM, though not for an administrator. This reports what
// PowerShell sees, in a sandboxed run and in an elevated one, and never fails.
func TestDiagnosticSandboxLanguageModeAsSystem(t *testing.T) {
	if !runningAsLocalSystem() {
		t.Skip("diagnostic for the agent running as SYSTEM")
	}
	const probe = `$ErrorActionPreference = 'Continue'
"LANG=" + $ExecutionContext.SessionState.LanguageMode
"USER=" + [System.Environment]::UserName
"PSV=" + $PSVersionTable.PSVersion
"PSLOCK_ENV=" + $env:__PSLockdownPolicy
try { "PSLOCK_REG=" + (Get-ItemProperty 'HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager\Environment' -ErrorAction Stop).__PSLockdownPolicy } catch { "PSLOCK_REG=error " + $_.Exception.Message }
try { $ExecutionContext.SessionState.LanguageMode = 'FullLanguage'; "RAISE=" + $ExecutionContext.SessionState.LanguageMode } catch { "RAISE=error " + $_.Exception.Message }
try { "EXECPOL=" + ((Get-ExecutionPolicy -List | ForEach-Object { $_.Scope.ToString() + ':' + $_.ExecutionPolicy.ToString() }) -join ',') } catch { "EXECPOL=error " + $_.Exception.Message }
try { "APPLOCKER=" + (Get-Service -Name AppIDSvc -ErrorAction Stop).Status } catch { "APPLOCKER=error " + $_.Exception.Message }
try { "WLDP=" + (Get-ItemProperty 'HKLM:\SYSTEM\CurrentControlSet\Control\CI\State' -ErrorAction Stop | Out-String).Trim() } catch { "WLDP=error " + $_.Exception.Message }`
	for _, mode := range []string{protocol.ExecElevated, protocol.ExecSandboxed} {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		code, stdout, stderr := runScriptSpec(ctx, scriptSpec{Shell: "powershell", Script: probe, Mode: mode})
		cancel()
		t.Logf("[%s] exit %d stderr=%q\n%s", mode, code, stderr, strings.ReplaceAll(strings.TrimSpace(stdout), "\r", ""))
	}
}
