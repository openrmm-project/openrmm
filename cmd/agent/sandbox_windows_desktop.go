//go:build windows

package main

import (
	"fmt"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The sandbox token is a restricted token: an access check passes only if one
// of its restricting SIDs is granted as well. A process that cannot open its
// window station and desktop cannot initialise user32 or its console, and dies
// at start with 0xC0000142 (STATUS_DLL_INIT_FAILED), whatever it runs.
//
// An interactive session grants its logon SID, which the token carries as a
// restricting SID. The agent runs as the LocalSystem service, in session 0, on
// a window station whose DACL names only SYSTEM and Administrators, so none of
// the restricting SIDs passes and no sandboxed script can start. CI found it:
// the same tests passed for an administrator and failed for SYSTEM.
//
// So the agent grants the SID of its own sandboxed runs (sandboxRunsSIDText) a
// small set of rights on its window station and desktop. A run of the service
// carries it both as a group and as a restricting SID (localServiceToken), so
// the one entry passes the two checks Windows makes. Only this agent puts it in
// a token, so no other program gains access. The rights are
// those user32 and the console need to start: to enumerate and read the
// station, and to read objects, create windows and menus on the desktop. They
// do not include hooks, journalling, writing to other threads' windows,
// switching desktops or the clipboard, and a Low Integrity process cannot send
// window messages to the higher integrity windows there in any case.
//
// Windows shares that station among the services that run as LocalSystem
// without a desktop of their own, so the rights stay at what a script needs. A
// program that opens a console or a window of its own needs more and does not
// start: in PowerShell, Start-Process needs -NoNewWindow.
var (
	sandboxUser32                 = windows.NewLazySystemDLL("user32.dll")
	procGetProcessWindowStation   = sandboxUser32.NewProc("GetProcessWindowStation")
	procGetThreadDesktop          = sandboxUser32.NewProc("GetThreadDesktop")
	procGetUserObjectInformationW = sandboxUser32.NewProc("GetUserObjectInformationW")
	procOpenWindowStationW        = sandboxUser32.NewProc("OpenWindowStationW")
	procOpenDesktopW              = sandboxUser32.NewProc("OpenDesktopW")
	procCloseWindowStation        = sandboxUser32.NewProc("CloseWindowStation")
	procCloseDesktop              = sandboxUser32.NewProc("CloseDesktop")
	sandboxDesktopGrant           sync.Mutex
	sandboxDesktopGranted         bool
)

const (
	uoiName = 2 // GetUserObjectInformation: the object's name

	// Rights on a window station (winuser.h WINSTA_*).
	winstaEnumDesktops      = 0x0001
	winstaReadAttributes    = 0x0002
	winstaAccessGlobalAtoms = 0x0020
	winstaEnumerate         = 0x0100
	sandboxWinstaRights     = winstaEnumDesktops | winstaReadAttributes | winstaAccessGlobalAtoms | winstaEnumerate

	// Rights on a desktop (winuser.h DESKTOP_*).
	desktopReadObjects   = 0x0001
	desktopCreateWindow  = 0x0002
	desktopCreateMenu    = 0x0004
	desktopEnumerate     = 0x0040
	sandboxDesktopRights = desktopReadObjects | desktopCreateWindow | desktopCreateMenu | desktopEnumerate

	readControl = 0x00020000
	writeDAC    = 0x00040000
)

// ensureSandboxDesktopAccess opens the agent's window station and desktop to
// sandboxed runs once per process. It does nothing unless the agent runs as
// LocalSystem: an agent started by a person has a logon SID that already
// passes, and its interactive desktop is not touched. Granting again is
// harmless (the entry is merged), which matters because the window station
// outlives the agent until the machine restarts.
func ensureSandboxDesktopAccess() error {
	if !runningAsLocalSystem() {
		return nil
	}
	sandboxDesktopGrant.Lock()
	defer sandboxDesktopGrant.Unlock()
	if sandboxDesktopGranted {
		return nil
	}
	if err := grantRunsOnOwnDesktop(sandboxWinstaRights, sandboxDesktopRights); err != nil {
		return fmt.Errorf("cannot open the agent's desktop to sandboxed runs: %w", err)
	}
	sandboxDesktopGranted = true
	return nil
}

func userObjectName(handle uintptr) (string, error) {
	var buf [256]uint16
	var needed uint32
	r, _, err := procGetUserObjectInformationW.Call(handle, uoiName,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*2), uintptr(unsafe.Pointer(&needed)))
	if r == 0 {
		return "", fmt.Errorf("GetUserObjectInformation: %w", err)
	}
	return windows.UTF16ToString(buf[:]), nil
}

// grantRunsOnOwnDesktop adds the SID of sandboxed runs to the DACL of the
// process's window station and of the calling thread's desktop, opening each by
// name with the rights to read and rewrite it.
func grantRunsOnOwnDesktop(winstaRights, desktopRights uint32) error {
	ws, _, err := procGetProcessWindowStation.Call()
	if ws == 0 {
		return fmt.Errorf("GetProcessWindowStation: %w", err)
	}
	wsName, err := userObjectName(ws)
	if err != nil {
		return err
	}
	dk, _, err := procGetThreadDesktop.Call(uintptr(windows.GetCurrentThreadId()))
	if dk == 0 {
		return fmt.Errorf("GetThreadDesktop: %w", err)
	}
	dkName, err := userObjectName(dk)
	if err != nil {
		return err
	}

	wsName16, err := windows.UTF16PtrFromString(wsName)
	if err != nil {
		return err
	}
	hws, _, err := procOpenWindowStationW.Call(uintptr(unsafe.Pointer(wsName16)), 0, readControl|writeDAC)
	if hws == 0 {
		return fmt.Errorf("OpenWindowStation(%s): %w", wsName, err)
	}
	defer procCloseWindowStation.Call(hws)
	if err := grantRuns(hws, winstaRights); err != nil {
		return fmt.Errorf("window station %s: %w", wsName, err)
	}

	dkName16, err := windows.UTF16PtrFromString(dkName)
	if err != nil {
		return err
	}
	hdk, _, err := procOpenDesktopW.Call(uintptr(unsafe.Pointer(dkName16)), 0, 0, readControl|writeDAC)
	if hdk == 0 {
		return fmt.Errorf("OpenDesktop(%s): %w", dkName, err)
	}
	defer procCloseDesktop.Call(hdk)
	if err := grantRuns(hdk, desktopRights); err != nil {
		return fmt.Errorf("desktop %s: %w", dkName, err)
	}
	return nil
}

// grantRuns merges an allow entry for sandboxed runs with the given rights into
// the DACL of a window station or desktop.
func grantRuns(handle uintptr, rights uint32) error {
	sd, err := windows.GetSecurityInfo(windows.Handle(handle), windows.SE_WINDOW_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read the DACL: %w", err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("read the DACL: %w", err)
	}
	sid, err := windows.StringToSid(sandboxRunsSIDText)
	if err != nil {
		return err
	}
	next, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.ACCESS_MASK(rights),
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       windows.NO_INHERITANCE,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_GROUP,
			TrusteeValue: windows.TrusteeValueFromSID(sid),
		},
	}}, dacl)
	runtime.KeepAlive(sid) // the entry holds its address as a number
	runtime.KeepAlive(sd)
	if err != nil {
		return fmt.Errorf("build the DACL: %w", err)
	}
	if err := windows.SetSecurityInfo(windows.Handle(handle), windows.SE_WINDOW_OBJECT,
		windows.DACL_SECURITY_INFORMATION, nil, nil, next, nil); err != nil {
		return fmt.Errorf("write the DACL: %w", err)
	}
	return nil
}
