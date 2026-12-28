//go:build windows

package main

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// A program that uses user32, PowerShell among them, connects to a window
// station and a desktop when it starts. One that cannot ends at once with
// 0xC0000142 (STATUS_DLL_INIT_FAILED), whatever it was going to do.
//
// Outside the session of a signed-in user, Windows takes the station from the
// logon session of the program: the name is Service-0x<high>-<low>$, and the
// desktop on it is Default. If there is none, Windows has the program create
// it, which a restricted token may not. A run of the installed agent has a logon
// session of its own (ownLogonSession), so the agent creates its station and
// desktop before it starts.
//
// They are the run's alone. Only SYSTEM and the per-job SID may open them, so a
// run shares neither windows nor the memory for them with another run or with
// the services that run as LocalSystem, which all use one station.
var (
	sandboxUser32               = windows.NewLazySystemDLL("user32.dll")
	procGetProcessWindowStation = sandboxUser32.NewProc("GetProcessWindowStation")
	procSetProcessWindowStation = sandboxUser32.NewProc("SetProcessWindowStation")
	procCreateWindowStationW    = sandboxUser32.NewProc("CreateWindowStationW")
	procCreateDesktopW          = sandboxUser32.NewProc("CreateDesktopW")
	procCloseWindowStation      = sandboxUser32.NewProc("CloseWindowStation")
	procCloseDesktop            = sandboxUser32.NewProc("CloseDesktop")

	// agentStation is the agent's own window station. A desktop is created on
	// the station of the whole process, so the agent moves to the run's for that
	// one call, one run at a time, and back. Nothing else in the agent uses
	// windows, and a program it starts meanwhile takes its station from its own
	// logon session.
	agentStationMu sync.Mutex
	agentStation   uintptr
)

const (
	cwfCreateOnly       = 1 // CreateWindowStation: fail if the name exists
	sandboxDesktopName  = "Default"
	allWinstaRights     = 0x000F037F // STANDARD_RIGHTS_REQUIRED | WINSTA_ALL_ACCESS
	allDesktopRights    = 0x000F01FF // STANDARD_RIGHTS_REQUIRED | every DESKTOP_* right
	readControl         = 0x00020000
	winstaEnumDesktops  = 0x0001
	winstaReadAttribute = 0x0002
	winstaClipboard     = 0x0004
	winstaGlobalAtoms   = 0x0020
	winstaEnumerate     = 0x0100
	desktopReadObjects  = 0x0001
	desktopCreateWindow = 0x0002
	desktopCreateMenu   = 0x0004
	desktopHookControl  = 0x0008
	desktopEnumerate    = 0x0040
	desktopWriteObjects = 0x0080

	// What Windows gives a service on a station of its own, without creating
	// desktops, ending the session and changing permissions.
	sandboxWinstaRights = readControl | winstaEnumDesktops | winstaReadAttribute |
		winstaClipboard | winstaGlobalAtoms | winstaEnumerate
	sandboxDesktopRights = readControl | desktopReadObjects | desktopCreateWindow |
		desktopCreateMenu | desktopHookControl | desktopEnumerate | desktopWriteObjects
)

// sandboxDesktop is the window station and the desktop of one run. They last as
// long as the agent holds them or a program of the run uses them.
type sandboxDesktop struct {
	name             string
	station, desktop uintptr
}

// sandboxStationName is the station Windows looks for when a program of this
// logon session starts.
func sandboxStationName(session windows.LUID) string {
	return fmt.Sprintf("Service-0x%x-%x$", uint32(session.HighPart), session.LowPart)
}

// newSandboxDesktop creates the window station and desktop of the run that token
// is for. It does nothing unless the agent runs as LocalSystem: a run of an
// agent somebody started by hand is in that person's logon session and uses the
// station of it.
func newSandboxDesktop(token windows.Token, jobSID *windows.SID) (*sandboxDesktop, error) {
	d := &sandboxDesktop{}
	if !runningAsLocalSystem() {
		return d, nil
	}
	session, err := logonSessionOf(token)
	if err != nil {
		return nil, err
	}
	d.name = sandboxStationName(session)
	if err := d.create(jobSID); err != nil {
		d.close()
		return nil, fmt.Errorf("cannot create the window station of the run: %w", err)
	}
	return d, nil
}

func (d *sandboxDesktop) create(jobSID *windows.SID) error {
	name, err := windows.UTF16PtrFromString(d.name)
	if err != nil {
		return err
	}
	desktopName, err := windows.UTF16PtrFromString(sandboxDesktopName)
	if err != nil {
		return err
	}
	stationAccess, err := sandboxObjectSecurity(allWinstaRights, sandboxWinstaRights, jobSID)
	if err != nil {
		return err
	}
	desktopAccess, err := sandboxObjectSecurity(allDesktopRights, sandboxDesktopRights, jobSID)
	if err != nil {
		return err
	}

	agentStationMu.Lock()
	defer agentStationMu.Unlock()
	if agentStation == 0 {
		own, _, err := procGetProcessWindowStation.Call()
		if own == 0 {
			return fmt.Errorf("GetProcessWindowStation: %w", err)
		}
		agentStation = own
	}
	// A station that is already there is not ours to use: it fails instead.
	station, _, err := procCreateWindowStationW.Call(uintptr(unsafe.Pointer(name)), cwfCreateOnly,
		allWinstaRights, uintptr(unsafe.Pointer(stationAccess)))
	if station == 0 {
		return fmt.Errorf("CreateWindowStation(%s): %w", d.name, err)
	}
	d.station = station
	if err := openToLowIntegrity(station); err != nil {
		return fmt.Errorf("window station %s: %w", d.name, err)
	}
	if r, _, err := procSetProcessWindowStation.Call(station); r == 0 {
		return fmt.Errorf("SetProcessWindowStation(%s): %w", d.name, err)
	}
	desktop, _, createErr := procCreateDesktopW.Call(uintptr(unsafe.Pointer(desktopName)), 0, 0, 0,
		allDesktopRights, uintptr(unsafe.Pointer(desktopAccess)))
	r, _, backErr := procSetProcessWindowStation.Call(agentStation)
	d.desktop = desktop
	if desktop == 0 {
		return fmt.Errorf("CreateDesktop(%s): %w", d.name, createErr)
	}
	if r == 0 {
		return fmt.Errorf("SetProcessWindowStation(the agent's): %w", backErr)
	}
	if err := openToLowIntegrity(desktop); err != nil {
		return fmt.Errorf("desktop of %s: %w", d.name, err)
	}
	return nil
}

// close gives the station and the desktop back. Windows removes them when the
// last program that uses them has ended.
func (d *sandboxDesktop) close() {
	if d.desktop != 0 {
		_, _, _ = procCloseDesktop.Call(d.desktop)
		d.desktop = 0
	}
	if d.station != 0 {
		_, _, _ = procCloseWindowStation.Call(d.station)
		d.station = 0
	}
}

// sandboxObjectSecurity gives SYSTEM all rights on a new window station or
// desktop, the run those of runRights, and nobody else any.
func sandboxObjectSecurity(allRights, runRights uint32, jobSID *windows.SID) (*windows.SecurityAttributes, error) {
	sd, err := windows.SecurityDescriptorFromString(fmt.Sprintf("D:P(A;;%#x;;;SY)(A;;%#x;;;%s)", allRights, runRights, jobSID))
	if err != nil {
		return nil, fmt.Errorf("build the permissions: %w", err)
	}
	attributes := &windows.SecurityAttributes{SecurityDescriptor: sd}
	attributes.Length = uint32(unsafe.Sizeof(*attributes))
	return attributes, nil
}

// openToLowIntegrity labels a window station or desktop Low Integrity, like the
// run it is for, which could not create a window on it otherwise.
func openToLowIntegrity(handle uintptr) error {
	sd, err := windows.SecurityDescriptorFromString("S:(ML;;NW;;;LW)")
	if err != nil {
		return err
	}
	label, _, err := sd.SACL()
	if err != nil {
		return err
	}
	if label == nil {
		return errors.New("no integrity label")
	}
	err = windows.SetSecurityInfo(windows.Handle(handle), windows.SE_WINDOW_OBJECT,
		windows.LABEL_SECURITY_INFORMATION, nil, nil, nil, label)
	runtime.KeepAlive(sd)
	if err != nil {
		return fmt.Errorf("write the integrity label: %w", err)
	}
	return nil
}
