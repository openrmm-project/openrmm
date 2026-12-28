//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/p1ngu/rmm/internal/protocol"
)

// sessionOf is logonSessionOf for a token the test counts on.
func sessionOf(t *testing.T, token windows.Token) windows.LUID {
	t.Helper()
	session, err := logonSessionOf(token)
	if err != nil {
		t.Fatal(err)
	}
	return session
}

// tokenOfHeldRun starts a sandboxed run that waits and opens its token.
func tokenOfHeldRun(t *testing.T, ctx context.Context) windows.Token {
	t.Helper()
	pid, mustRun := startHeldRun(t, ctx, nil)
	mustRun("when its token was read")
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(process)
	var token windows.Token
	if err := windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { token.Close() })
	return token
}

// The logon session decides who a program is on the network and which network
// connections it shares. A run of the installed agent has one of its own.
func TestSandboxedWindowsRunHasItsOwnLogonSession(t *testing.T) {
	if !runningAsLocalSystem() {
		t.Skip("needs the agent running as LocalSystem, as installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	agent := sessionOf(t, windows.GetCurrentProcessToken())
	first, second := sessionOf(t, tokenOfHeldRun(t, ctx)), sessionOf(t, tokenOfHeldRun(t, ctx))
	for _, run := range []windows.LUID{first, second} {
		if run == agent || run == localServiceSession {
			t.Errorf("a run is in the logon session %+v, which is the agent's (%+v) or that of every Local Service program (%+v)", run, agent, localServiceSession)
		}
	}
	if first == second {
		t.Errorf("two runs share the logon session %+v", first)
	}
}

// Windows services may decide by the user of a token and not by what it can
// open. A run of the installed agent is not SYSTEM: it is Local Service, with
// no privilege but the one every program has, and no administrative group.
func TestSandboxedWindowsRunIsNotTheAgentsIdentity(t *testing.T) {
	if !runningAsLocalSystem() {
		t.Skip("needs the agent running as LocalSystem, as installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	token := tokenOfHeldRun(t, ctx)
	user, err := token.GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if !user.User.Sid.IsWellKnown(windows.WinLocalServiceSid) {
		t.Errorf("the run's user is %s, want Local Service", user.User.Sid)
	}
	groups, err := token.GetTokenGroups()
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range groups.AllGroups() {
		t.Logf("group %s, attributes %#x", g.Sid, g.Attributes)
		if g.Attributes&windows.SE_GROUP_ENABLED != 0 && (isPrivilegedWindowsSID(g.Sid) || g.Sid.IsWellKnown(windows.WinRestrictedCodeSid)) {
			t.Errorf("the run belongs to %s", g.Sid)
		}
	}
	var n uint32
	_ = windows.GetTokenInformation(token, windows.TokenPrivileges, nil, 0, &n)
	buf := make([]byte, n)
	if n == 0 {
		t.Fatal("the privileges of the run cannot be read")
	}
	if err := windows.GetTokenInformation(token, windows.TokenPrivileges, &buf[0], n, &n); err != nil {
		t.Fatal(err)
	}
	var traverse windows.LUID
	name, _ := windows.UTF16PtrFromString("SeChangeNotifyPrivilege")
	if err := windows.LookupPrivilegeValue(nil, name, &traverse); err != nil {
		t.Fatal(err)
	}
	for _, p := range (*windows.Tokenprivileges)(unsafe.Pointer(&buf[0])).AllPrivileges() {
		if p.Luid != traverse {
			t.Errorf("the run holds the privilege %+v", p.Luid)
		}
	}
}

// The account a script sees for itself. What whoami prints about the groups, and
// which of them have a name, is for the record.
func TestSandboxedWindowsRunSaysWhoItIs(t *testing.T) {
	if !runningAsLocalSystem() {
		t.Skip("needs the agent running as LocalSystem, as installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	code, stdout, stderr := runScriptSpec(ctx, scriptSpec{
		Shell: "powershell",
		Mode:  protocol.ExecSandboxed,
		Script: `Write-Output ("WHO=" + (& whoami.exe))
foreach ($what in '/user', '/groups', '/logonid', '/priv') {
  $said = (& whoami.exe $what 2>&1 | Out-String).Trim()
  Write-Output ("whoami " + $what + ": exit " + $LASTEXITCODE + "` + "`n" + `" + $said)
}
foreach ($g in [System.Security.Principal.WindowsIdentity]::GetCurrent().Groups) {
  try { $name = $g.Translate([System.Security.Principal.NTAccount]).Value } catch { $name = $_.Exception.InnerException.GetType().Name + ": " + $_.Exception.InnerException.Message }
  Write-Output ("group " + $g.Value + ": " + $name)
}
exit 0`,
	})
	t.Logf("code=%d stderr=%q\n%s", code, stderr, stdout)
	if code != 0 || !strings.Contains(strings.ToLower(stdout), `who=nt authority\local service`) {
		t.Errorf("whoami does not print Local Service: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	// The same question to the tokens the run's is made from.
	jobSID, err := newJobSandboxSID()
	if err != nil {
		t.Fatal(err)
	}
	for name, signIn := range map[string]func(*windows.SID) (windows.Token, error){
		"signed in":   localServiceToken,
		"own session": sandboxBaseToken,
	} {
		token, err := signIn(jobSID)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, "whoami.exe", "/groups")
		cmd.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(token), CreationFlags: windows.CREATE_NO_WINDOW}
		out, err := cmd.CombinedOutput()
		t.Logf("whoami /groups, token %q: %v\n%s", name, err, out)
		token.Close()
	}
}

// The base of a sandbox token is checked after Windows hands it over: one that
// is somebody else, or that lacks the run's own SID, runs nothing.
func TestSandboxRefusesABaseTokenThatIsNotWhatItAskedFor(t *testing.T) {
	jobSID, err := newJobSandboxSID()
	if err != nil {
		t.Fatal(err)
	}
	if err := checkSandboxIdentity(windows.GetCurrentProcessToken(), jobSID); !errors.Is(err, errSandboxIdentityUnexpected) {
		t.Errorf("this program's own token was taken for a sandbox base: %v", err)
	}
	if !runningAsLocalSystem() {
		return
	}
	base, err := sandboxBaseToken(jobSID)
	if err != nil {
		t.Fatal(err)
	}
	defer base.Close()
	// Local Service, with the run's SID, but in the session its programs share.
	service, err := localServiceToken(jobSID)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if err := checkSandboxIdentity(service, jobSID); !errors.Is(err, errSandboxIdentityUnexpected) {
		t.Errorf("a token in the logon session of Local Service was accepted: %v", err)
	}
	other, err := newJobSandboxSID()
	if err != nil {
		t.Fatal(err)
	}
	if err := checkSandboxIdentity(base, other); !errors.Is(err, errSandboxIdentityUnexpected) {
		t.Errorf("the base of one run was taken for another's: %v", err)
	}
}

// asToken runs do on a thread that has taken token on.
func asToken(t *testing.T, token windows.Token, do func()) {
	t.Helper()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var thread windows.Token
	if err := windows.DuplicateTokenEx(token, windows.TOKEN_QUERY|windows.TOKEN_IMPERSONATE, nil,
		windows.SecurityImpersonation, windows.TokenImpersonation, &thread); err != nil {
		t.Fatal(err)
	}
	defer thread.Close()
	if err := windows.SetThreadToken(nil, thread); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := windows.RevertToSelf(); err != nil {
			panic(err)
		}
	}()
	do()
}

// Other services run as Local Service too. Being the same user as a run gives
// them nothing of it: what a run creates belongs to its own SID.
func TestLocalServiceCannotReachASandboxedRun(t *testing.T) {
	if !runningAsLocalSystem() {
		t.Skip("needs the agent running as LocalSystem, as installed")
	}
	jobSID, err := newJobSandboxSID()
	if err != nil {
		t.Fatal(err)
	}
	run, agentSID, err := createWindowsSandboxToken(jobSID)
	if err != nil {
		t.Fatal(err)
	}
	defer run.Close()
	// Local Service as another service has it: without this run's SID.
	other, err := newJobSandboxSID()
	if err != nil {
		t.Fatal(err)
	}
	service, err := localServiceToken(other)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	base, err := windowsSandboxBase(agentSID)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(base, "openrmm-test-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := lockWindowsSandboxDir(dir, agentSID, jobSID.String()); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "work.txt")
	var writeErr, readErr error
	asToken(t, run, func() {
		writeErr = os.WriteFile(file, []byte("of the run"), 0o600)
		_, readErr = os.ReadFile(file)
	})
	if writeErr != nil || readErr != nil {
		t.Fatalf("control: the run cannot use its own directory: write=%v read=%v", writeErr, readErr)
	}
	owned, err := windows.GetNamedSecurityInfo(file, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if owner, _, err := owned.Owner(); err != nil || !owner.Equals(jobSID) {
		t.Errorf("the file of the run belongs to %v (%v), want the run's own SID %s", owner, err, jobSID)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	pid, mustRun := startHeldRun(t, ctx, nil)
	open := func(rights uint32) error {
		h, err := windows.OpenProcess(rights, false, uint32(pid))
		if err == nil {
			_ = windows.CloseHandle(h)
		}
		return err
	}
	if err := open(windows.PROCESS_VM_READ); err != nil {
		t.Fatalf("control: the agent cannot open the run's process: %v", err)
	}
	toService, err := windows.SecurityDescriptorFromString("D:(A;;FA;;;LS)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := toService.DACL()
	if err != nil {
		t.Fatal(err)
	}
	asToken(t, service, func() {
		// An owner may usually change the permissions of what it owns.
		if err := windows.SetNamedSecurityInfo(file, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err == nil {
			t.Error("Local Service changed the permissions of a file of a run")
		}
		if raw, err := os.ReadFile(file); err == nil {
			t.Errorf("Local Service read a file of a run: %q", raw)
		}
		for _, rights := range []uint32{windows.PROCESS_VM_READ, windows.PROCESS_TERMINATE, windows.WRITE_DAC} {
			if open(rights) == nil {
				t.Errorf("Local Service opened the process of a run with rights %#x", rights)
			}
		}
	})
	runtime.KeepAlive(toService)
	mustRun("after Local Service tried to open it")
}

// Reaching this same computer by a network name gives a sandboxed run nothing
// it does not have by the local path. The elevated run is the control: where it
// cannot use a name either, the computer does not share files that way and the
// name proves nothing.
func TestSandboxedWindowsRunGainsNothingByNetworkName(t *testing.T) {
	dir := t.TempDir()
	if err := restrictAgentDir(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "known.txt"), []byte("known"), 0o600); err != nil {
		t.Fatal(err)
	}
	service := func(host, mode string) string {
		return fmt.Sprintf("OpenRMMSandboxNameTest-%s-%s-%d", host, mode, os.Getpid())
	}
	volume := filepath.VolumeName(dir)
	if len(volume) != 2 {
		t.Skipf("no drive letter in %s", dir)
	}
	try := func(host, mode string) map[string]string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		t.Cleanup(func() { _ = exec.Command("sc.exe", "delete", service(host, mode)).Run() })
		share := `\\` + host + `\` + volume[:1] + `$` + strings.TrimPrefix(dir, volume)
		code, stdout, stderr := runScriptSpec(ctx, scriptSpec{Shell: "powershell", Mode: mode, Script: fmt.Sprintf(`$d = '%s'
try { Write-Output ('READ=' + [IO.File]::ReadAllText($d + '\known.txt')) } catch { Write-Output ('READ=no: ' + $_.Exception.InnerException.Message) }
try { [IO.File]::WriteAllText($d + '\%s.txt', 'x'); Write-Output 'WRITE=done' } catch { Write-Output ('WRITE=no: ' + $_.Exception.InnerException.Message) }
$null = sc.exe '\\%[3]s' create '%[4]s' binPath= 'cmd.exe /c exit' type= own start= demand
Write-Output "SERVICE_CREATE=$LASTEXITCODE"
if ($LASTEXITCODE -eq 0) { $null = sc.exe '\\%[3]s' delete '%[4]s' }
exit 0`, share, mode, host, service(host, mode))})
		vals := map[string]string{}
		for _, line := range strings.Split(stdout, "\n") {
			if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
				vals[k] = v
			}
		}
		t.Logf("%s at %s: %v", mode, host, vals)
		if code != 0 || vals["READ"] == "" || vals["WRITE"] == "" || vals["SERVICE_CREATE"] == "" {
			t.Fatalf("the %s script did not try everything: code=%d stdout=%q stderr=%q", mode, code, stdout, stderr)
		}
		return vals
	}
	for _, host := range []string{"localhost", "127.0.0.1", os.Getenv("COMPUTERNAME")} {
		if host == "" {
			continue
		}
		// The sandboxed run first: a connection the control opens could serve it.
		run := try(host, protocol.ExecSandboxed)
		control := try(host, protocol.ExecElevated)
		if control["READ"] == "known" && run["READ"] == "known" {
			t.Errorf("a sandboxed script read a protected file through %s", host)
		}
		if control["WRITE"] == "done" && run["WRITE"] == "done" {
			t.Errorf("a sandboxed script wrote a protected file through %s", host)
		}
		// Everybody may connect to the service manager, by the local path too.
		// To create a service, which runs as SYSTEM, takes an administrator.
		if control["SERVICE_CREATE"] == "0" && run["SERVICE_CREATE"] == "0" {
			t.Errorf("a sandboxed script created a service through %s", host)
		}
	}
}
