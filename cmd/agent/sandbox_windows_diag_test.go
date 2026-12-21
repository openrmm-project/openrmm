//go:build windows

package main

import (
	"errors"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Temporary diagnostic, to be deleted with the fix it prepares. Every sandboxed
// PowerShell run exits with 0xC0000142 (STATUS_DLL_INIT_FAILED) when the agent
// runs as SYSTEM, which is how the service runs, while the same tests pass as
// an ordinary administrator. This test only reports: it never fails. It
// narrows the cause down by starting a trivial program under tokens that add
// the sandbox's restrictions one at a time, then again after the window station
// and the desktop have been opened to the RESTRICTED SID (S-1-5-12), which is
// among the sandbox token's restricting SIDs and which a service's desktop
// does not grant.

var (
	diagUser32                  = windows.NewLazySystemDLL("user32.dll")
	diagProcGetProcessWindowStn = diagUser32.NewProc("GetProcessWindowStation")
	diagProcGetThreadDesktop    = diagUser32.NewProc("GetThreadDesktop")
	diagProcGetUserObjectInfoW  = diagUser32.NewProc("GetUserObjectInformationW")
	diagProcOpenWindowStationW  = diagUser32.NewProc("OpenWindowStationW")
	diagProcOpenDesktopW        = diagUser32.NewProc("OpenDesktopW")
	diagProcCloseWindowStation  = diagUser32.NewProc("CloseWindowStation")
	diagProcCloseDesktop        = diagUser32.NewProc("CloseDesktop")
	diagKernel32                = windows.NewLazySystemDLL("kernel32.dll")
	diagProcGetCurrentThreadID  = diagKernel32.NewProc("GetCurrentThreadId")
)

const (
	diagUOIName     = 2
	diagReadControl = 0x00020000
	diagWriteDAC    = 0x00040000
	// WINSTA_* and DESKTOP_* bits.
	diagWinstaMinimal  = 0x1 | 0x2 | 0x20 | 0x100 // enum desktops, read attributes, global atoms, enumerate
	diagWinstaAll      = 0x37F
	diagDesktopMinimal = 0x1 | 0x2 | 0x4 | 0x40 // read objects, create window, create menu, enumerate
	diagDesktopAll     = 0x1FF
)

func diagObjectName(h uintptr) string {
	var buf [256]uint16
	var needed uint32
	r, _, _ := diagProcGetUserObjectInfoW.Call(h, diagUOIName, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*2), uintptr(unsafe.Pointer(&needed)))
	if r == 0 {
		return ""
	}
	return windows.UTF16ToString(buf[:])
}

type diagObjects struct {
	winsta  uintptr
	desktop uintptr
}

// openDiagObjects opens the process's own window station and desktop by name
// with the rights to read and rewrite their DACLs.
func openDiagObjects(t *testing.T) (diagObjects, bool) {
	t.Helper()
	ws, _, _ := diagProcGetProcessWindowStn.Call()
	tid, _, _ := diagProcGetCurrentThreadID.Call()
	dk, _, _ := diagProcGetThreadDesktop.Call(tid)
	wsName, dkName := diagObjectName(ws), diagObjectName(dk)
	t.Logf("window station %q, desktop %q", wsName, dkName)
	name16, err := windows.UTF16PtrFromString(wsName)
	if err != nil {
		t.Logf("window station name: %v", err)
		return diagObjects{}, false
	}
	hws, _, e1 := diagProcOpenWindowStationW.Call(uintptr(unsafe.Pointer(name16)), 0, diagReadControl|diagWriteDAC)
	if hws == 0 {
		t.Logf("OpenWindowStation: %v", e1)
		return diagObjects{}, false
	}
	dk16, _ := windows.UTF16PtrFromString(dkName)
	hdk, _, e2 := diagProcOpenDesktopW.Call(uintptr(unsafe.Pointer(dk16)), 0, 0, diagReadControl|diagWriteDAC)
	if hdk == 0 {
		t.Logf("OpenDesktop: %v", e2)
		diagProcCloseWindowStation.Call(hws)
		return diagObjects{}, false
	}
	return diagObjects{winsta: hws, desktop: hdk}, true
}

func (o diagObjects) close() {
	diagProcCloseDesktop.Call(o.desktop)
	diagProcCloseWindowStation.Call(o.winsta)
}

func diagSDDL(t *testing.T, label string, h uintptr) {
	t.Helper()
	sd, err := windows.GetSecurityInfo(windows.Handle(h), windows.SE_WINDOW_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Logf("%s DACL: %v", label, err)
		return
	}
	t.Logf("%s DACL: %s", label, sd.String())
}

func diagGrantRestricted(h uintptr, mask uint32) error {
	sd, err := windows.GetSecurityInfo(windows.Handle(h), windows.SE_WINDOW_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	sid, err := windows.CreateWellKnownSid(windows.WinRestrictedCodeSid)
	if err != nil {
		return err
	}
	entries := []windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.ACCESS_MASK(mask),
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       windows.NO_INHERITANCE,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_WELL_KNOWN_GROUP,
			TrusteeValue: windows.TrusteeValueFromSID(sid),
		},
	}}
	next, err := windows.ACLFromEntries(entries, dacl)
	if err != nil {
		return err
	}
	return windows.SetSecurityInfo(windows.Handle(h), windows.SE_WINDOW_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, next, nil)
}

// diagToken builds a token from the current one with only the restrictions asked.
func diagToken(duplicate, restrictSIDs, lowIL bool) (windows.Token, error) {
	var cur windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(),
		windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY|windows.TOKEN_ASSIGN_PRIMARY|windows.TOKEN_ADJUST_DEFAULT, &cur); err != nil {
		return 0, err
	}
	defer cur.Close()
	if duplicate {
		var dup windows.Token
		err := windows.DuplicateTokenEx(cur, windows.MAXIMUM_ALLOWED, nil, windows.SecurityImpersonation, windows.TokenPrimary, &dup)
		return dup, err
	}
	var restrict []windows.SIDAndAttributes
	if restrictSIDs {
		for _, wk := range []windows.WELL_KNOWN_SID_TYPE{windows.WinWorldSid, windows.WinBuiltinUsersSid, windows.WinAuthenticatedUserSid, windows.WinRestrictedCodeSid} {
			sid, err := windows.CreateWellKnownSid(wk)
			if err != nil {
				return 0, err
			}
			restrict = append(restrict, windows.SIDAndAttributes{Sid: sid})
		}
	}
	var restrictPtr uintptr
	if len(restrict) > 0 {
		restrictPtr = uintptr(unsafe.Pointer(&restrict[0]))
	}
	var out windows.Token
	r, _, e := procCreateRestrictedToken.Call(uintptr(cur), uintptr(disableMaxPrivilege), 0, 0, 0, 0, uintptr(len(restrict)), restrictPtr, uintptr(unsafe.Pointer(&out)))
	if r == 0 {
		return 0, e
	}
	if lowIL {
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

func diagRun(t *testing.T, label string, token windows.Token, prog string, args ...string) {
	t.Helper()
	cmd := exec.Command(prog, args...)
	cmd.Dir = `C:\Windows`
	cmd.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(token), CreationFlags: windows.CREATE_NO_WINDOW}
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	switch {
	case err == nil:
		t.Logf("%-46s exit 0 out=%q", label, strings.TrimSpace(string(out)))
	case errors.As(err, &ee):
		t.Logf("%-46s exit %#x out=%q", label, uint32(ee.ExitCode()), strings.TrimSpace(string(out)))
	default:
		t.Logf("%-46s did not start: %v", label, err)
	}
}

func TestDiagnosticSandboxTokenAsSystem(t *testing.T) {
	if !runningAsLocalSystem() {
		t.Skip("diagnostic for the agent running as SYSTEM")
	}
	if groups, err := windows.GetCurrentProcessToken().GetTokenGroups(); err == nil {
		for _, g := range groups.AllGroups() {
			if g.Sid != nil {
				t.Logf("token group %s attributes %#x", g.Sid.String(), g.Attributes)
			}
		}
	}
	objs, ok := openDiagObjects(t)
	if ok {
		defer objs.close()
		diagSDDL(t, "window station", objs.winsta)
		diagSDDL(t, "desktop", objs.desktop)
	}

	cmdExe := `C:\Windows\System32\cmd.exe`
	psExe := `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`
	psArgs := []string{"-NoProfile", "-NonInteractive", "-Command", "exit 7"}
	run := func(stage string) {
		for _, v := range []struct {
			name                string
			dup, restrict, lowI bool
		}{
			{"plain duplicate", true, false, false},
			{"max privilege stripped", false, false, false},
			{"+ restricting SIDs", false, true, false},
			{"+ Low integrity", false, false, true},
			{"+ restricting SIDs + Low integrity", false, true, true},
		} {
			tok, err := diagToken(v.dup, v.restrict, v.lowI)
			if err != nil {
				t.Logf("%s %s: token: %v", stage, v.name, err)
				continue
			}
			diagRun(t, stage+" cmd "+v.name, tok, cmdExe, "/c", "exit 7")
			diagRun(t, stage+" powershell "+v.name, tok, psExe, psArgs...)
			tok.Close()
		}
	}
	run("[as is]")
	if !ok {
		return
	}
	if err := diagGrantRestricted(objs.winsta, diagWinstaMinimal); err != nil {
		t.Logf("grant window station (minimal): %v", err)
	}
	if err := diagGrantRestricted(objs.desktop, diagDesktopMinimal); err != nil {
		t.Logf("grant desktop (minimal): %v", err)
	}
	run("[RESTRICTED minimal]")
	if err := diagGrantRestricted(objs.winsta, diagWinstaAll); err != nil {
		t.Logf("grant window station (all): %v", err)
	}
	if err := diagGrantRestricted(objs.desktop, diagDesktopAll); err != nil {
		t.Logf("grant desktop (all): %v", err)
	}
	run("[RESTRICTED all]")
	diagSDDL(t, "window station after", objs.winsta)
	diagSDDL(t, "desktop after", objs.desktop)
}
