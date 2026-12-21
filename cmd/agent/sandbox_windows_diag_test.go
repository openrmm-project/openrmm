//go:build windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Temporary diagnostic, deleted with the fix it prepares. A sandboxed
// PowerShell run that did not ask for ConstrainedLanguage is in it anyway when
// the agent runs as SYSTEM, though not for an administrator. This starts
// PowerShell under tokens that add one property of the sandbox token at a time
// and reports the language mode and what the run can read. It never fails.

const diagProbe = `$ErrorActionPreference = 'Continue'
"LANG=" + $ExecutionContext.SessionState.LanguageMode
"TEMP=" + $env:TEMP
foreach ($k in 'HKLM:\SOFTWARE\Policies\Microsoft\Windows\Safer\CodeIdentifiers','HKLM:\SOFTWARE\Policies\Microsoft\Windows\SrpV2','HKLM:\SYSTEM\CurrentControlSet\Control\Srp\GP','HKLM:\SOFTWARE\Microsoft\PowerShell\1\ShellIds\Microsoft.PowerShell','HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager\Environment') {
  try { $null = Get-Item -LiteralPath $k -ErrorAction Stop; "REG ok   " + $k } catch { "REG fail " + $k + " : " + $_.CategoryInfo.Reason }
}
foreach ($k in 'Registry::HKEY_CURRENT_USER','Registry::HKEY_CURRENT_USER\Software','Registry::HKEY_CURRENT_USER\Software\Policies\Microsoft\Windows\Safer\CodeIdentifiers','Registry::HKEY_USERS\.DEFAULT') {
  try { $null = Get-Item -LiteralPath $k -ErrorAction Stop; "HKCU ok   " + $k } catch { "HKCU fail " + $k + " : " + $_.CategoryInfo.Reason }
}
try { Set-Content -LiteralPath ($env:TEMP + '\probe.ps1') -Value 'x' -ErrorAction Stop; "WRITE ok" } catch { "WRITE fail : " + $_.CategoryInfo.Reason }
try { $null = Get-Content -LiteralPath 'C:\Windows\System32\drivers\etc\hosts' -ErrorAction Stop; "READ hosts ok" } catch { "READ hosts fail : " + $_.CategoryInfo.Reason }`

type diagKnobs struct {
	maxPriv, disableGroups, restrict, lowIL, defaultDACL bool
	extra                                                []string // extra restricting SIDs
}

func diagToken(k diagKnobs, jobSID *windows.SID) (windows.Token, error) {
	var cur windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(),
		windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY|windows.TOKEN_ASSIGN_PRIMARY|windows.TOKEN_ADJUST_DEFAULT, &cur); err != nil {
		return 0, err
	}
	defer cur.Close()
	var disable, restrict []windows.SIDAndAttributes
	if k.disableGroups {
		for _, wk := range []windows.WELL_KNOWN_SID_TYPE{
			windows.WinBuiltinAdministratorsSid, windows.WinBuiltinPowerUsersSid, windows.WinBuiltinBackupOperatorsSid,
			windows.WinBuiltinAccountOperatorsSid, windows.WinBuiltinSystemOperatorsSid, windows.WinAccountEnterpriseAdminsSid,
		} {
			if sid, err := windows.CreateWellKnownSid(wk); err == nil {
				disable = append(disable, windows.SIDAndAttributes{Sid: sid})
			}
		}
	}
	if k.restrict {
		for _, wk := range []windows.WELL_KNOWN_SID_TYPE{windows.WinWorldSid, windows.WinBuiltinUsersSid, windows.WinAuthenticatedUserSid, windows.WinRestrictedCodeSid} {
			sid, err := windows.CreateWellKnownSid(wk)
			if err != nil {
				return 0, err
			}
			restrict = append(restrict, windows.SIDAndAttributes{Sid: sid})
		}
		if groups, err := cur.GetTokenGroups(); err == nil {
			for _, g := range groups.AllGroups() {
				if g.Attributes&windows.SE_GROUP_LOGON_ID != 0 && g.Sid != nil {
					restrict = append(restrict, windows.SIDAndAttributes{Sid: g.Sid})
				}
			}
		}
		restrict = append(restrict, windows.SIDAndAttributes{Sid: jobSID})
		for _, text := range k.extra {
			sid, err := windows.StringToSid(text)
			if err != nil {
				return 0, err
			}
			restrict = append(restrict, windows.SIDAndAttributes{Sid: sid})
		}
	}
	var flags uintptr
	if k.maxPriv {
		flags = disableMaxPrivilege
	}
	var disablePtr, restrictPtr uintptr
	if len(disable) > 0 {
		disablePtr = uintptr(unsafe.Pointer(&disable[0]))
	}
	if len(restrict) > 0 {
		restrictPtr = uintptr(unsafe.Pointer(&restrict[0]))
	}
	var out windows.Token
	r, _, e := procCreateRestrictedToken.Call(uintptr(cur), flags, uintptr(len(disable)), disablePtr, 0, 0,
		uintptr(len(restrict)), restrictPtr, uintptr(unsafe.Pointer(&out)))
	if r == 0 {
		return 0, e
	}
	if k.defaultDACL {
		sd, err := windows.SecurityDescriptorFromString("D:(A;;GA;;;SY)(A;;GA;;;BA)(A;;GA;;;RC)(A;;GA;;;" + jobSID.String() + ")")
		if err != nil {
			out.Close()
			return 0, err
		}
		dacl, _, err := sd.DACL()
		if err != nil {
			out.Close()
			return 0, err
		}
		tdd := struct{ DefaultDacl *windows.ACL }{DefaultDacl: dacl}
		if err := windows.SetTokenInformation(out, windows.TokenDefaultDacl, (*byte)(unsafe.Pointer(&tdd)), uint32(unsafe.Sizeof(tdd))); err != nil {
			out.Close()
			return 0, err
		}
	}
	if k.lowIL {
		low, err := windows.StringToSid(lowIntegritySIDText)
		if err != nil {
			out.Close()
			return 0, err
		}
		tml := windows.Tokenmandatorylabel{Label: windows.SIDAndAttributes{Sid: low, Attributes: windows.SE_GROUP_INTEGRITY}}
		buf := make([]byte, uint32(unsafe.Sizeof(tml))+uint32(low.Len()))
		*(*windows.Tokenmandatorylabel)(unsafe.Pointer(&buf[0])) = tml
		if err := windows.SetTokenInformation(out, windows.TokenIntegrityLevel, &buf[0], uint32(len(buf))); err != nil {
			out.Close()
			return 0, err
		}
	}
	return out, nil
}

func diagRun(t *testing.T, label string, token windows.Token, jobDir string) {
	t.Helper()
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", diagProbe)
	cmd.Dir = jobDir
	cmd.Env = sandboxWindowsEnv(jobDir, scriptSpec{Shell: "powershell"})
	cmd.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(token), CreationFlags: windows.CREATE_NO_WINDOW}
	out, err := cmd.CombinedOutput()
	text := strings.ReplaceAll(strings.TrimSpace(string(out)), "\r", "")
	var ee *exec.ExitError
	switch {
	case err == nil:
		t.Logf("== %s: exit 0\n%s", label, text)
	case errors.As(err, &ee):
		t.Logf("== %s: exit %#x\n%s", label, uint32(ee.ExitCode()), text)
	default:
		t.Logf("== %s: did not start: %v", label, err)
	}
}

func TestDiagnosticSandboxLanguageModeAsSystem(t *testing.T) {
	if !runningAsLocalSystem() {
		t.Skip("diagnostic for the agent running as SYSTEM")
	}
	if err := ensureSandboxDesktopAccess(); err != nil {
		t.Fatal(err)
	}
	jobSID, err := newJobSandboxSID()
	if err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	base, err := windowsSandboxBase(user.User.Sid.String())
	if err != nil {
		t.Fatal(err)
	}
	jobDir, err := os.MkdirTemp(base, "diag-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(jobDir)
	if err := lockWindowsSandboxDir(jobDir, user.User.Sid.String(), jobSID.String()); err != nil {
		t.Fatal(err)
	}

	for _, key := range []string{`USERS\.DEFAULT`, `CURRENT_USER`} {
		sd, err := windows.GetNamedSecurityInfo(key, windows.SE_REGISTRY_KEY, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Logf("DACL of %s: %v", key, err)
			continue
		}
		t.Logf("DACL of %s: %s", key, sd.String())
	}

	full := diagKnobs{maxPriv: true, disableGroups: true, restrict: true, lowIL: true, defaultDACL: true}
	withExtra := func(sids ...string) diagKnobs { k := full; k.extra = sids; return k }
	variants := []struct {
		label string
		knobs diagKnobs
	}{
		{"A no restriction at all", diagKnobs{}},
		{"H1 max privilege stripped + default DACL", diagKnobs{maxPriv: true, defaultDACL: true}},
		{"H2 default DACL + Low integrity", diagKnobs{maxPriv: true, defaultDACL: true, lowIL: true}},
		{"H3 default DACL + restricting SIDs (no Low IL)", diagKnobs{maxPriv: true, defaultDACL: true, restrict: true}},
		{"H4 production-like (default DACL, restricting, Low IL)", full},
		{"X1 production-like + restricting SYSTEM (S-1-5-18)", withExtra("S-1-5-18")},
		{"X2 production-like + restricting SERVICE (S-1-5-6)", withExtra("S-1-5-6")},
		{"X3 production-like + restricting Console Logon (S-1-2-1)", withExtra("S-1-2-1")},
	}
	for _, v := range variants {
		token, err := diagToken(v.knobs, jobSID)
		if err != nil {
			t.Logf("== %s: token: %v", v.label, err)
			continue
		}
		diagRun(t, v.label, token, jobDir)
		token.Close()
	}
	token, _, err := createWindowsSandboxToken(jobSID)
	if err != nil {
		t.Logf("== G production token: %v", err)
		return
	}
	defer token.Close()
	diagRun(t, "G production token", token, jobDir)
}
