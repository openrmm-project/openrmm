//go:build windows

package main

import (
	"context"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/p1ngu/rmm/internal/protocol"
)

var (
	procOpenWindowStationW        = sandboxUser32.NewProc("OpenWindowStationW")
	procGetUserObjectInformationW = sandboxUser32.NewProc("GetUserObjectInformationW")
	procAccessCheck               = sandboxAdvapi32.NewProc("AccessCheck")
)

// openStation opens a window station to read its permissions.
func openStation(t *testing.T, name string) (uintptr, error) {
	t.Helper()
	name16, err := windows.UTF16PtrFromString(name)
	if err != nil {
		t.Fatal(err)
	}
	h, _, err := procOpenWindowStationW.Call(uintptr(unsafe.Pointer(name16)), 0, readControl)
	if h == 0 {
		return 0, err
	}
	return h, nil
}

func userObjectName(t *testing.T, handle uintptr) string {
	t.Helper()
	const uoiName = 2 // UOI_NAME
	var buf [256]uint16
	var needed uint32
	if r, _, err := procGetUserObjectInformationW.Call(handle, uoiName,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*2), uintptr(unsafe.Pointer(&needed))); r == 0 {
		t.Fatalf("GetUserObjectInformation: %v", err)
	}
	return windows.UTF16ToString(buf[:])
}

// genericMapping is GENERIC_MAPPING: what read, write, execute and all stand for.
type genericMapping struct{ read, write, execute, all uint32 }

var (
	winstaMapping = genericMapping{
		read:    readControl | winstaEnumDesktops | winstaEnumerate | winstaReadAttribute | 0x0200, // read the screen
		write:   readControl | winstaClipboard | 0x0008 | 0x0010,                                   // create desktops, write attributes
		execute: readControl | winstaGlobalAtoms | 0x0040,                                          // end the session
		all:     allWinstaRights,
	}
	desktopMapping = genericMapping{
		read:    readControl | desktopReadObjects | desktopEnumerate,
		write:   readControl | desktopCreateWindow | desktopCreateMenu | desktopHookControl | desktopWriteObjects | 0x0130, // journals, switch
		execute: readControl | 0x0100,                                                                                      // switch
		all:     allDesktopRights,
	}
)

// rightsOf asks Windows which rights token has on a window station or desktop,
// integrity label included. None is 0.
func rightsOf(t *testing.T, token windows.Token, handle uintptr, mapping genericMapping) uint32 {
	t.Helper()
	sd, err := windows.GetSecurityInfo(windows.Handle(handle), windows.SE_WINDOW_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.GROUP_SECURITY_INFORMATION|
			windows.DACL_SECURITY_INFORMATION|windows.LABEL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	var client windows.Token // AccessCheck takes an impersonation token
	if err := windows.DuplicateTokenEx(token, windows.TOKEN_QUERY|windows.TOKEN_IMPERSONATE, nil,
		windows.SecurityImpersonation, windows.TokenImpersonation, &client); err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var privileges [64]uint32 // PRIVILEGE_SET
	size := uint32(unsafe.Sizeof(privileges))
	var granted, allowed uint32
	if r, _, err := procAccessCheck.Call(uintptr(unsafe.Pointer(sd)), uintptr(client), maximumAllowed,
		uintptr(unsafe.Pointer(&mapping)), uintptr(unsafe.Pointer(&privileges[0])), uintptr(unsafe.Pointer(&size)),
		uintptr(unsafe.Pointer(&granted)), uintptr(unsafe.Pointer(&allowed))); r == 0 {
		t.Fatalf("AccessCheck: %v", err)
	}
	if allowed == 0 {
		return 0
	}
	return granted
}

// allowedOn returns who the DACL of a window station or desktop admits, with
// which rights.
func allowedOn(t *testing.T, handle uintptr) map[string]uint32 {
	t.Helper()
	sd, err := windows.GetSecurityInfo(windows.Handle(handle), windows.SE_WINDOW_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		t.Fatalf("no DACL: %v", err)
	}
	allowed := map[string]uint32{}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			t.Fatal(err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			continue
		}
		allowed[(*windows.SID)(unsafe.Pointer(&ace.SidStart)).String()] |= uint32(ace.Mask)
	}
	return allowed
}

// ownSandboxDesktop makes the token and the desktop of a run that never starts.
func ownSandboxDesktop(t *testing.T) (*sandboxDesktop, windows.Token, *windows.SID) {
	t.Helper()
	jobSID, err := newJobSandboxSID()
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := createWindowsSandboxToken(jobSID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { token.Close() })
	d, err := newSandboxDesktop(token, jobSID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.close)
	return d, token, jobSID
}

func TestSandboxStationIsNamedAfterTheLogonSession(t *testing.T) {
	for want, session := range map[string]windows.LUID{
		"Service-0x0-3e7$":        {LowPart: 0x3e7}, // the documented name of LocalSystem's
		"Service-0x1-abcdef01$":   {HighPart: 1, LowPart: 0xabcdef01},
		"Service-0xffffffff-0$":   {HighPart: -1},
		"Service-0x0-ffffffff$":   {LowPart: 0xffffffff},
		"Service-0x7fffffff-10a$": {HighPart: 0x7fffffff, LowPart: 0x10a},
	} {
		if got := sandboxStationName(session); got != want {
			t.Errorf("%+v: %q, want %q", session, got, want)
		}
	}
}

// Each run of the service has a window station and desktop that SYSTEM and that
// run may open, and nobody else: not another run, and not Local Service, the
// account runs have in common with other services.
func TestSandboxedWindowsRunHasItsOwnDesktop(t *testing.T) {
	if !runningAsLocalSystem() {
		t.Skip("covers the agent running as SYSTEM, as the service does")
	}
	stationOf := func() string {
		h, _, _ := procGetProcessWindowStation.Call()
		return userObjectName(t, h)
	}
	before := stationOf()
	first, firstToken, firstSID := ownSandboxDesktop(t)
	second, secondToken, _ := ownSandboxDesktop(t)
	if after := stationOf(); after != before {
		t.Errorf("the agent moved from the window station %s to %s", before, after)
	}
	if first.name == second.name || first.name == before {
		t.Errorf("stations are shared: agent %s, runs %s and %s", before, first.name, second.name)
	}
	if name := userObjectName(t, first.station); !strings.EqualFold(name, first.name) {
		t.Errorf("the station is named %q, want %q", name, first.name)
	}
	if name := userObjectName(t, first.desktop); !strings.EqualFold(name, sandboxDesktopName) {
		t.Errorf("the desktop is named %q, want %q", name, sandboxDesktopName)
	}
	other, err := newJobSandboxSID()
	if err != nil {
		t.Fatal(err)
	}
	service, err := localServiceToken(other)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	for what, object := range map[string]struct {
		handle   uintptr
		all, run uint32
		mapping  genericMapping
	}{
		"window station": {first.station, allWinstaRights, sandboxWinstaRights, winstaMapping},
		"desktop":        {first.desktop, allDesktopRights, sandboxDesktopRights, desktopMapping},
	} {
		allowed := allowedOn(t, object.handle)
		if len(allowed) != 2 || allowed["S-1-5-18"] != object.all || allowed[firstSID.String()] != object.run {
			t.Errorf("the %s admits %#x, want SYSTEM with %#x and the run with %#x", what, allowed, object.all, object.run)
		}
		for who, c := range map[string]struct {
			token windows.Token
			want  uint32
		}{
			"the run itself": {firstToken, object.run}, // the control
			"another run":    {secondToken, 0},
			"Local Service":  {service, 0},
		} {
			if got := rightsOf(t, c.token, object.handle, object.mapping); got != c.want {
				t.Errorf("%s has the rights %#x on the %s, want %#x", who, got, what, c.want)
			}
		}
	}
	// The agent's own station, which other services use, is not opened to runs.
	agents, err := openStation(t, before)
	if err != nil {
		t.Fatalf("OpenWindowStation(%s): %v", before, err)
	}
	defer procCloseWindowStation.Call(agents)
	if allowed := allowedOn(t, agents); allowed[firstSID.String()] != 0 || allowed["S-1-5-12"] != 0 || allowed["S-1-5-19"] != 0 {
		t.Errorf("the agent's window station admits a run: %#x", allowed)
	}

	name := first.name
	first.close()
	if h, err := openStation(t, name); err == nil {
		_, _, _ = procCloseWindowStation.Call(h)
		t.Errorf("the window station %s is still there after the run gave it back", name)
	}
}

// A run whose station cannot be made does not start on another one.
func TestSandboxDesktopRefusesAStationThatIsAlreadyThere(t *testing.T) {
	if !runningAsLocalSystem() {
		t.Skip("covers the agent running as SYSTEM, as the service does")
	}
	first, token, jobSID := ownSandboxDesktop(t)
	if d, err := newSandboxDesktop(token, jobSID); err == nil {
		d.close()
		t.Errorf("the station %s was taken a second time", first.name)
	}
}

// Not as SYSTEM, a run stays on the desktop of the person's session.
func TestSandboxDesktopIsNotMadeForAnAgentRunByAPerson(t *testing.T) {
	if runningAsLocalSystem() {
		t.Skip("covers an agent run by a person")
	}
	if d, _, _ := ownSandboxDesktop(t); d.station != 0 || d.desktop != 0 {
		t.Errorf("a window station was made: %+v", d)
	}
}

// The agent is on the station of a run while it makes the desktop there. A
// program it starts at that moment is on the agent's station all the same.
func TestSandboxSetupDoesNotMoveOtherPrograms(t *testing.T) {
	if !runningAsLocalSystem() {
		t.Skip("covers the agent running as SYSTEM, as the service does")
	}
	d, _, _ := ownSandboxDesktop(t)
	agentStationMu.Lock()
	defer agentStationMu.Unlock()
	if r, _, err := procSetProcessWindowStation.Call(d.station); r == 0 {
		t.Fatal(err)
	}
	defer func() {
		if r, _, err := procSetProcessWindowStation.Call(agentStation); r == 0 {
			t.Errorf("the agent did not get back to its station: %v", err)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	code, stdout, stderr := runScriptSpec(ctx, scriptSpec{Shell: "powershell", Mode: protocol.ExecElevated, Script: windowStationScript})
	own := sandboxStationName(sessionOf(t, windows.GetCurrentProcessToken()))
	if code != 0 || !strings.Contains(stdout, "STATION="+own+"\r\n") {
		t.Errorf("the elevated script is not on %s: code=%d stdout=%q stderr=%q", own, code, stdout, stderr)
	}
}

const windowStationScript = `Add-Type -Namespace OpenRMM -Name Station -MemberDefinition @'
[DllImport("user32.dll")] public static extern IntPtr GetProcessWindowStation();
[DllImport("user32.dll")] public static extern IntPtr GetThreadDesktop(uint thread);
[DllImport("kernel32.dll")] public static extern uint GetCurrentThreadId();
[DllImport("user32.dll", CharSet=CharSet.Unicode)] public static extern bool GetUserObjectInformationW(IntPtr h, int what, System.Text.StringBuilder text, int size, out int needed);
public static string Of(IntPtr h) { var b = new System.Text.StringBuilder(256); int n; return GetUserObjectInformationW(h, 2, b, 512, out n) ? b.ToString() : "?"; }
'@
Write-Output ('STATION=' + [OpenRMM.Station]::Of([OpenRMM.Station]::GetProcessWindowStation()))
Write-Output ('DESKTOP=' + [OpenRMM.Station]::Of([OpenRMM.Station]::GetThreadDesktop([OpenRMM.Station]::GetCurrentThreadId())))
try { Write-Output ('NEW_CONSOLE=' + (Start-Process cmd.exe -ArgumentList '/c exit 7' -Wait -PassThru).ExitCode) } catch { Write-Output ('NEW_CONSOLE=' + $_.Exception.Message) }
exit 0`

// Where a script finds itself: an elevated one on the agent's station, a
// sandboxed one of the service on its own. In both a program that opens a console
// of its own starts (NEW_CONSOLE=7).
func TestSandboxedWindowsRunIsOnItsOwnStation(t *testing.T) {
	stations := map[string]string{}
	for _, mode := range []string{protocol.ExecElevated, protocol.ExecSandboxed} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		code, stdout, stderr := runScriptSpec(ctx, scriptSpec{Shell: "powershell", Mode: mode, Script: windowStationScript})
		cancel()
		t.Logf("%s: code=%d stdout=%q stderr=%q", mode, code, stdout, stderr)
		for _, line := range strings.Split(stdout, "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "STATION="); ok {
				stations[mode] = v
			}
		}
		if (mode == protocol.ExecElevated || runningAsLocalSystem()) && !strings.Contains(stdout, "NEW_CONSOLE=7") {
			t.Errorf("a program with a console of its own did not run in the %s script: stdout=%q", mode, stdout)
		}
		if code != 0 || stations[mode] == "" || stations[mode] == "?" {
			t.Fatalf("the %s script did not name its station: code=%d stdout=%q stderr=%q", mode, code, stdout, stderr)
		}
	}
	if shared := stations[protocol.ExecElevated] == stations[protocol.ExecSandboxed]; shared == runningAsLocalSystem() {
		t.Errorf("stations: %v", stations)
	}
}
