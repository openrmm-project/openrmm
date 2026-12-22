//go:build windows

package main

import (
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// aceMaskFor returns the rights an allow entry for sid carries in the DACL of a
// window station or desktop, and how many such entries there are.
func aceMaskFor(t *testing.T, handle uintptr, want *windows.SID) (mask uint32, count int) {
	t.Helper()
	sd, err := windows.GetSecurityInfo(windows.Handle(handle), windows.SE_WINDOW_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		t.Fatalf("no DACL: %v", err)
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			t.Fatal(err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			continue
		}
		if (*windows.SID)(unsafe.Pointer(&ace.SidStart)).Equals(want) {
			mask |= uint32(ace.Mask)
			count++
		}
	}
	return mask, count
}

// As the service, the sandbox needs the agent's own window station and desktop
// opened to the RESTRICTED SID, and to nothing more than the rights listed.
func TestSandboxDesktopAccessGrantsRestrictedOnlyTheRightsItNeeds(t *testing.T) {
	if !runningAsLocalSystem() {
		t.Skip("covers the agent running as SYSTEM, as the service does")
	}
	for i := 0; i < 2; i++ { // a second grant merges into the same entry
		if err := grantRestrictedOnOwnDesktop(sandboxWinstaRights, sandboxDesktopRights); err != nil {
			t.Fatal(err)
		}
	}
	restricted, err := windows.CreateWellKnownSid(windows.WinRestrictedCodeSid)
	if err != nil {
		t.Fatal(err)
	}
	ws, _, _ := procGetProcessWindowStation.Call()
	wsName, err := userObjectName(ws)
	if err != nil {
		t.Fatal(err)
	}
	wsName16, _ := windows.UTF16PtrFromString(wsName)
	hws, _, e := procOpenWindowStationW.Call(uintptr(unsafe.Pointer(wsName16)), 0, readControl)
	if hws == 0 {
		t.Fatalf("OpenWindowStation: %v", e)
	}
	defer procCloseWindowStation.Call(hws)
	if mask, n := aceMaskFor(t, hws, restricted); n != 1 || mask != sandboxWinstaRights {
		t.Errorf("window station: %d entries for RESTRICTED with rights %#x, want one with %#x", n, mask, sandboxWinstaRights)
	}

	dk, _, _ := procGetThreadDesktop.Call(uintptr(windows.GetCurrentThreadId()))
	dkName, err := userObjectName(dk)
	if err != nil {
		t.Fatal(err)
	}
	dkName16, _ := windows.UTF16PtrFromString(dkName)
	hdk, _, e := procOpenDesktopW.Call(uintptr(unsafe.Pointer(dkName16)), 0, 0, readControl)
	if hdk == 0 {
		t.Fatalf("OpenDesktop: %v", e)
	}
	defer procCloseDesktop.Call(hdk)
	if mask, n := aceMaskFor(t, hdk, restricted); n != 1 || mask != sandboxDesktopRights {
		t.Errorf("desktop: %d entries for RESTRICTED with rights %#x, want one with %#x", n, mask, sandboxDesktopRights)
	}
	if strings.TrimSpace(wsName) == "" || strings.TrimSpace(dkName) == "" {
		t.Errorf("unnamed window station %q or desktop %q", wsName, dkName)
	}
}

// Not as SYSTEM, the interactive desktop is left alone.
func TestSandboxDesktopAccessLeavesAnInteractiveDesktopAlone(t *testing.T) {
	if runningAsLocalSystem() {
		t.Skip("covers an agent run by a person")
	}
	if err := ensureSandboxDesktopAccess(); err != nil {
		t.Fatal(err)
	}
	if sandboxDesktopGranted {
		t.Error("the desktop of a person's session was opened to RESTRICTED")
	}
}
