//go:build windows

package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/p1ngu/rmm/internal/protocol"
)

var (
	sandboxAdvapi32           = windows.NewLazySystemDLL("advapi32.dll")
	procCreateRestrictedToken = sandboxAdvapi32.NewProc("CreateRestrictedToken")
)

const (
	// DISABLE_MAX_PRIVILEGE strips every token privilege except
	// SeChangeNotifyPrivilege (bypass traverse checking). WRITE_RESTRICTED is
	// intentionally NOT set so restricting SIDs bound BOTH reads and writes
	// (preventing a sandboxed worker from reading the SYSTEM/Admin-only
	// agent statedir).
	disableMaxPrivilege = 0x1
	lowIntegritySIDText = "S-1-16-4096"
)

// constrainedLanguagePrefix is the first statement of a sandboxed PowerShell
// script that asked for ConstrainedLanguageMode. Lowering the language mode is
// allowed from FullLanguage and cannot be undone inside the session. The
// __PSLockdownPolicy environment variable does not do this: Windows PowerShell
// ignores it unless it is set for the whole machine.
const constrainedLanguagePrefix = "$ExecutionContext.SessionState.LanguageMode = 'ConstrainedLanguage'\n"

// runSandboxExec is unused on Windows: token restriction, Low Integrity, and
// Job Object containment are applied directly by the parent before resuming
// the suspended child process.
func runSandboxExec() {}

// newJobSandboxSID generates a fresh, per-job synthetic SID so each sandboxed
// run's temporary directory is accessible to that job alone and inaccessible
// to concurrent sandboxed jobs and standard local users.
func newJobSandboxSID() (*windows.SID, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, err
	}
	text := fmt.Sprintf("S-1-5-21-%d-%d-%d-%d",
		binary.LittleEndian.Uint32(raw[0:4]),
		binary.LittleEndian.Uint32(raw[4:8]),
		binary.LittleEndian.Uint32(raw[8:12]),
		binary.LittleEndian.Uint32(raw[12:16]))
	return windows.StringToSid(text)
}

// runSandboxReap is a Unix entrypoint too: on Windows the Job Object ends the
// whole run.
func runSandboxReap(string, string) { runSandboxExec() }

// windowsSandboxBase returns the directory the per-job directories are created
// in, preparing it first.
//
// It is not the user's temporary directory. A restricted token passes an access
// check only if one of its restricting SIDs is granted too, and the folders
// above a profile or system temp directory (C:\Users\<name>, C:\Windows\Temp)
// grant nothing to them, so the worker could not list them. .NET lists every
// folder on the way to the current directory when it expands a short name such
// as RUNNER~1, so PowerShell failed at its first command with "access denied"
// on its own working directory. This directory grants BUILTIN\Users only
// read and list on itself, which is what the walk needs; each job directory
// below it carries its own protected ACL, so nothing here exposes a job.
//
// Every user may add folders to ProgramData, so both levels are created and
// checked one at a time (prepareSandboxFolder).
func windowsSandboxBase(currentUserSID string) (string, error) {
	root, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	if err != nil || root == "" {
		root = os.Getenv("ProgramData")
	}
	if root == "" {
		return "", fmt.Errorf("cannot locate the ProgramData folder")
	}
	return sandboxBaseIn(root, currentUserSID)
}

func sandboxBaseIn(root, currentUserSID string) (string, error) {
	var sddl strings.Builder
	sddl.WriteString("D:P(A;;FA;;;SY)(A;;FA;;;BA)")
	if !strings.EqualFold(currentUserSID, "S-1-5-18") && !strings.EqualFold(currentUserSID, "S-1-5-32-544") {
		sddl.WriteString("(A;;FA;;;")
		sddl.WriteString(currentUserSID)
		sddl.WriteString(")")
	}
	// 0x1200a9 is FILE_GENERIC_READ|FILE_GENERIC_EXECUTE: list, traverse, read
	// attributes. No inheritance flag, so it applies to this directory alone.
	sddl.WriteString("(A;;0x1200a9;;;BU)")
	sd, err := windows.SecurityDescriptorFromString(sddl.String())
	if err != nil {
		return "", fmt.Errorf("build sandbox base descriptor: %w", err)
	}
	dir := root
	for _, name := range []string{"OpenRMM", "sandbox"} {
		dir = filepath.Join(dir, name)
		if err := prepareSandboxFolder(dir, sd, currentUserSID); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// errUntrustedFolder is a folder on the way to the job directories that somebody
// else created, or that is not a folder.
var errUntrustedFolder = errors.New("not created by this agent, SYSTEM or Administrators")

// prepareSandboxFolder makes dir a real folder of ours with the permissions of
// sd. The folder is created with them, never opened to others for a moment.
//
// One that is already there may have been planted by any local user before the
// first sandboxed run: a folder of theirs, or a junction that leads the agent,
// which is SYSTEM, somewhere else. It is moved aside, contents and all, and a
// new one takes its place, so nobody can turn sandboxed scripts off by creating
// a folder first. It is refused when it cannot be moved, or when somebody keeps
// putting it back.
func prepareSandboxFolder(dir string, sd *windows.SECURITY_DESCRIPTOR, currentUserSID string) error {
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	attributes := windows.SecurityAttributes{SecurityDescriptor: sd}
	attributes.Length = uint32(unsafe.Sizeof(attributes))
	for attempt := 0; ; attempt++ {
		if err := windows.CreateDirectory(name, &attributes); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			return fmt.Errorf("cannot create %s: %w", dir, err)
		}
		runtime.KeepAlive(sd)
		err := claimSandboxFolder(dir, sd, currentUserSID)
		if err == nil || !errors.Is(err, errUntrustedFolder) {
			return err
		}
		if attempt == 3 {
			return err
		}
		aside := fmt.Sprintf("%s.refused-%d-%d", dir, time.Now().UnixNano(), attempt)
		if moveErr := moveAside(dir, aside); moveErr != nil {
			return fmt.Errorf("%w; it could not be moved aside: %v", err, moveErr)
		}
		log.Printf("security: %v; it was moved to %s", err, aside)
	}
}

// moveAside renames a folder whose permissions may shut the agent out.
func moveAside(from, to string) error {
	return overFilePermissions(func() error { return os.Rename(from, to) })
}

// removeSandboxDir deletes the directory of a finished run. A script can create
// a folder in it that shuts the agent out, which must not keep it on the disk.
func removeSandboxDir(dir string) {
	if os.RemoveAll(dir) == nil {
		return
	}
	if err := overFilePermissions(func() error { return os.RemoveAll(dir) }); err != nil {
		log.Printf("cannot remove the directory of a sandboxed run: %v", err)
	}
}

// overFilePermissions runs do with the backup and restore privileges, which
// SYSTEM and administrators hold and which pass over the permissions of files.
// They are turned on for this thread and this call alone. Without them do still
// runs.
func overFilePermissions(do func() error) error {
	runtime.LockOSThread()
	if err := windows.ImpersonateSelf(windows.SecurityImpersonation); err != nil {
		runtime.UnlockOSThread()
		return do()
	}
	enableThreadPrivilege("SeBackupPrivilege")
	enableThreadPrivilege("SeRestorePrivilege")
	err := do()
	if revertErr := windows.RevertToSelf(); revertErr != nil {
		// The thread stays locked, and ends with the goroutine, rather than serve
		// another one with privileges it did not ask for. The caller stops too.
		return fmt.Errorf("RevertToSelf: %w", revertErr)
	}
	runtime.UnlockOSThread()
	return err
}

func enableThreadPrivilege(name string) {
	var token windows.Token
	if err := windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, true, &token); err != nil {
		return
	}
	defer token.Close()
	name16, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return
	}
	privileges := windows.Tokenprivileges{PrivilegeCount: 1}
	if err := windows.LookupPrivilegeValue(nil, name16, &privileges.Privileges[0].Luid); err != nil {
		return
	}
	privileges.Privileges[0].Attributes = windows.SE_PRIVILEGE_ENABLED
	_ = windows.AdjustTokenPrivileges(token, false, &privileges, 0, nil, nil)
}

// claimSandboxFolder checks the folder and sets its permissions through one
// handle, opened without following a link, so the folder that was checked is
// the one that is changed.
func claimSandboxFolder(dir string, sd *windows.SECURITY_DESCRIPTOR, currentUserSID string) error {
	h, attrs, err := openNoFollow(dir, windows.READ_CONTROL|windows.WRITE_DAC|windows.FILE_READ_ATTRIBUTES)
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		// Our own folder never refuses us: somebody closed this one to the agent.
		return fmt.Errorf("%s refuses this agent: %w", dir, errUntrustedFolder)
	}
	if err != nil {
		return fmt.Errorf("cannot open %s: %w", dir, err)
	}
	defer windows.CloseHandle(h)
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || attrs&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return fmt.Errorf("%s is a link or a file: %w", dir, errUntrustedFolder)
	}
	current, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("cannot read the owner of %s: %w", dir, err)
	}
	owner, _, err := current.Owner()
	if err != nil || owner == nil {
		return fmt.Errorf("cannot read the owner of %s: %v", dir, err)
	}
	if !isPrivilegedWindowsSID(owner) && !strings.EqualFold(owner.String(), currentUserSID) {
		return fmt.Errorf("%s is owned by %s: %w", dir, owner, errUntrustedFolder)
	}
	runtime.KeepAlive(current)
	// This call changes the folder and nothing else. SetSecurityInfo would also
	// rewrite what the folder already holds, other runs' directories and
	// whatever a user may have put there, a link included.
	if err := windows.SetKernelObjectSecurity(h,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, sd); err != nil {
		return fmt.Errorf("apply sandbox base ACL to %s: %w", dir, err)
	}
	runtime.KeepAlive(sd)
	return nil
}

// sandboxDirRights is what a run may do in its own directory: everything but
// change permissions and owners, which would let it shut the agent out of what
// the agent has to delete. It is FILE_ALL_ACCESS without WRITE_DAC and
// WRITE_OWNER.
const sandboxDirRights = "0x1301ff"

// lockWindowsSandboxDir sets a protected DACL granting full control only to
// SYSTEM, Administrators and the current process user, and sandboxDirRights to
// this job's unique SID, together with a Low Integrity mandatory label so the
// Low Integrity worker can write inside its isolated temp directory while
// remaining blocked from modifying Medium/High/System objects anywhere else.
func lockWindowsSandboxDir(dir, currentUserSID, jobSID string) error {
	var aces strings.Builder
	aces.WriteString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)")
	if !strings.EqualFold(currentUserSID, "S-1-5-18") && !strings.EqualFold(currentUserSID, "S-1-5-32-544") {
		aces.WriteString("(A;OICI;FA;;;")
		aces.WriteString(currentUserSID)
		aces.WriteString(")")
	}
	aces.WriteString("(A;OICI;" + sandboxDirRights + ";;;")
	aces.WriteString(jobSID)
	aces.WriteString(")S:(ML;OICI;NW;;;LW)")

	sd, err := windows.SecurityDescriptorFromString(aces.String())
	if err != nil {
		return fmt.Errorf("build sandbox dir descriptor: %w", err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("read sandbox dir DACL: %w", err)
	}
	sacl, _, err := sd.SACL()
	if err != nil {
		return fmt.Errorf("read sandbox dir SACL: %w", err)
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION|windows.LABEL_SECURITY_INFORMATION,
		nil, nil, dacl, sacl); err != nil {
		return fmt.Errorf("apply sandbox dir ACL: %w", err)
	}
	return nil
}

// createWindowsSandboxToken returns the restricted Low Integrity primary token
// a run gets (RFC #349 Phase 2), and the SID of the agent's own account. The
// token:
//   - is not the agent's identity when the agent is SYSTEM, and belongs to a
//     logon session of its own (sandboxBaseToken);
//   - has no privileges (DISABLE_MAX_PRIVILEGE);
//   - has the well-known administrative group SIDs disabled;
//   - carries restricting SIDs (Everyone, BUILTIN\Users, Authenticated Users,
//     RESTRICTED, optional LogonSessionId, and the per-job SID) WITHOUT SYSTEM
//     or Administrators so dual AccessCheck denies statedir reads/writes and
//     system-directory writes whoever the agent runs as;
//   - is Low Integrity (S-1-16-4096) for OS-wide No-Write-Up enforcement;
//   - has a TokenDefaultDacl that lets the child open what it creates, its own
//     process included, and another sandboxed run not;
//   - makes the per-job SID the owner of what the run creates, when the agent is
//     SYSTEM (ownWhatTheRunCreates).
func createWindowsSandboxToken(jobSID *windows.SID) (windows.Token, string, error) {
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return 0, "", fmt.Errorf("GetTokenUser: %w", err)
	}
	agentSID := tu.User.Sid.String()
	base, err := sandboxBaseToken(jobSID)
	if err != nil {
		return 0, "", err
	}
	defer base.Close()
	token, err := restrictSandboxToken(base, agentSID, jobSID)
	if err != nil {
		return 0, "", err
	}
	return token, agentSID, nil
}

const (
	logonService         = 5 // LOGON32_LOGON_SERVICE
	logonNewCredentials  = 9 // LOGON32_LOGON_NEW_CREDENTIALS
	logonProviderDefault = 0 // LOGON32_PROVIDER_DEFAULT
	logonProviderWinNT50 = 3 // LOGON32_PROVIDER_WINNT50
)

var (
	procLogonUserW               = sandboxAdvapi32.NewProc("LogonUserW")
	procLogonUserExExW           = sandboxAdvapi32.NewProc("LogonUserExExW")
	procImpersonateLoggedOnUser  = sandboxAdvapi32.NewProc("ImpersonateLoggedOnUser")
	procAllocateLocallyUniqueID  = sandboxAdvapi32.NewProc("AllocateLocallyUniqueId")
	errSandboxIdentityUnexpected = errors.New("Windows returned another identity than the one asked for")
)

// sandboxBaseToken returns the token a sandbox token is derived from.
//
// Restricting a token limits what it opens on this computer. It changes neither
// its user nor its logon session, and both speak for the program elsewhere: a
// Windows service that works on behalf of its callers may look at the user
// alone, and the network looks at the session. For the installed agent both are
// SYSTEM's, so a run must keep neither.
//
//   - The user is Local Service, the least privileged account Windows has for a
//     service (localServiceToken).
//   - The logon session is new, made for this run, with a name and a random
//     password that exist nowhere. Local Service has one session for the whole
//     computer, and a session keeps the network connections made in it, so one
//     run could use a share another had connected to with a password. A script
//     that needs a share names an account for it. The session ends with the
//     last process that uses it.
//
// Only SYSTEM may start a program as somebody else. An agent somebody runs by
// hand keeps that person's identity and session.
func sandboxBaseToken(jobSID *windows.SID) (windows.Token, error) {
	if !runningAsLocalSystem() {
		var token windows.Token
		if err := windows.OpenProcessToken(windows.CurrentProcess(),
			windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY|windows.TOKEN_ASSIGN_PRIMARY|windows.TOKEN_ADJUST_DEFAULT,
			&token); err != nil {
			return 0, fmt.Errorf("OpenProcessToken: %w", err)
		}
		return token, nil
	}
	service, err := localServiceToken(jobSID)
	if err != nil {
		return 0, fmt.Errorf("cannot sign in Local Service for the run: %w", err)
	}
	defer service.Close()
	token, err := ownLogonSession(service)
	if err != nil {
		return 0, fmt.Errorf("cannot create a logon session for the run: %w", err)
	}
	// What the rest of the sandbox counts on, read back from Windows. A token
	// that is not what was asked for runs nothing.
	if err := checkSandboxIdentity(token, jobSID); err != nil {
		token.Close()
		return 0, err
	}
	return token, nil
}

// localServiceToken signs in Local Service with the groups a run needs besides
// its own: a logon SID, LOCAL and the per-job SID.
//
// An access check on a restricted token is made twice, with the token's own
// SIDs and with its restricting SIDs, and both must pass. The per-job SID is a
// restricting SID of the run as well (restrictSandboxToken), so it passes both:
// what is opened to it is open to the run, and nothing has to be opened to Local
// Service, which other services use. It may also own things
// (ownWhatTheRunCreates).
//
// RESTRICTED is a restricting SID only. Other programs' sandboxes open their own
// processes to it, so as a group it would open those to a run.
func localServiceToken(jobSID *windows.SID) (windows.Token, error) {
	logonSID, err := newLogonSID()
	if err != nil {
		return 0, err
	}
	local, err := windows.CreateWellKnownSid(windows.WinLocalSid)
	if err != nil {
		return 0, err
	}
	const enabled = windows.SE_GROUP_MANDATORY | windows.SE_GROUP_ENABLED_BY_DEFAULT | windows.SE_GROUP_ENABLED
	groups := struct { // TOKEN_GROUPS
		count  uint32
		groups [3]windows.SIDAndAttributes
	}{count: 3, groups: [3]windows.SIDAndAttributes{
		{Sid: logonSID, Attributes: enabled | windows.SE_GROUP_LOGON_ID},
		{Sid: local, Attributes: enabled},
		{Sid: jobSID, Attributes: enabled | windows.SE_GROUP_OWNER},
	}}
	if err := procLogonUserExExW.Find(); err != nil {
		return 0, err
	}
	user, err := windows.UTF16PtrFromString("LocalService")
	if err != nil {
		return 0, err
	}
	domain, err := windows.UTF16PtrFromString("NT AUTHORITY")
	if err != nil {
		return 0, err
	}
	var token windows.Token
	r, _, callErr := procLogonUserExExW.Call(uintptr(unsafe.Pointer(user)), uintptr(unsafe.Pointer(domain)), 0,
		logonService, logonProviderDefault, uintptr(unsafe.Pointer(&groups)), uintptr(unsafe.Pointer(&token)), 0, 0, 0, 0)
	runtime.KeepAlive(&groups)
	if r == 0 {
		return 0, callErr
	}
	return token, nil
}

// newLogonSID makes the SID that names a logon (S-1-5-5-x-y). Windows adds one
// itself only when it is given no groups.
func newLogonSID() (*windows.SID, error) {
	var id windows.LUID
	if r, _, err := procAllocateLocallyUniqueID.Call(uintptr(unsafe.Pointer(&id))); r == 0 {
		return nil, fmt.Errorf("AllocateLocallyUniqueId: %w", err)
	}
	return windows.StringToSid(fmt.Sprintf("S-1-5-5-%d-%d", uint32(id.HighPart), id.LowPart))
}

// ownLogonSession returns a copy of token in a logon session of its own. This
// kind of logon keeps the identity of whoever asks for it on this computer and
// replaces the credentials used elsewhere, so the thread takes token on to ask.
func ownLogonSession(token windows.Token) (windows.Token, error) {
	var secret [24]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return 0, err
	}
	var text [3]*uint16
	for i, s := range []string{"openrmm-sandbox", ".", hex.EncodeToString(secret[:])} {
		p, err := windows.UTF16PtrFromString(s)
		if err != nil {
			return 0, err
		}
		text[i] = p
	}
	runtime.LockOSThread()
	if r, _, err := procImpersonateLoggedOnUser.Call(uintptr(token)); r == 0 {
		runtime.UnlockOSThread()
		return 0, fmt.Errorf("ImpersonateLoggedOnUser: %w", err)
	}
	var own windows.Token
	r, _, callErr := procLogonUserW.Call(uintptr(unsafe.Pointer(text[0])), uintptr(unsafe.Pointer(text[1])),
		uintptr(unsafe.Pointer(text[2])), logonNewCredentials, logonProviderWinNT50, uintptr(unsafe.Pointer(&own)))
	if err := windows.RevertToSelf(); err != nil {
		// The thread stays locked, and ends with the goroutine, rather than
		// serve another one with an identity it did not ask for.
		if r != 0 {
			own.Close()
		}
		return 0, fmt.Errorf("RevertToSelf: %w", err)
	}
	runtime.UnlockOSThread()
	if r == 0 {
		return 0, callErr
	}
	return own, nil
}

// localServiceSession is the logon session of every Local Service program
// (LOCALSERVICE_LUID).
var localServiceSession = windows.LUID{LowPart: 0x3e5}

// logonSessionOf returns the logon session a token belongs to
// (TOKEN_STATISTICS.AuthenticationId).
func logonSessionOf(token windows.Token) (windows.LUID, error) {
	var stats struct {
		TokenID, AuthenticationID windows.LUID
		Rest                      [40]byte
	}
	var n uint32
	if err := windows.GetTokenInformation(token, windows.TokenStatistics,
		(*byte)(unsafe.Pointer(&stats)), uint32(unsafe.Sizeof(stats)), &n); err != nil {
		return windows.LUID{}, fmt.Errorf("read the logon session: %w", err)
	}
	return stats.AuthenticationID, nil
}

// checkSandboxIdentity refuses a base token whose user is not Local Service,
// whose logon session is the agent's or the one Local Service programs share, or
// that lacks the per-job SID among its groups.
func checkSandboxIdentity(token windows.Token, jobSID *windows.SID) error {
	tu, err := token.GetTokenUser()
	if err != nil {
		return fmt.Errorf("GetTokenUser: %w", err)
	}
	if !tu.User.Sid.IsWellKnown(windows.WinLocalServiceSid) {
		return fmt.Errorf("the run's user is %s: %w", tu.User.Sid, errSandboxIdentityUnexpected)
	}
	session, err := logonSessionOf(token)
	if err != nil {
		return err
	}
	agent, err := logonSessionOf(windows.GetCurrentProcessToken())
	if err != nil {
		return err
	}
	if session == agent || session == localServiceSession {
		return fmt.Errorf("the run's logon session is not its own: %w", errSandboxIdentityUnexpected)
	}
	groups, err := token.GetTokenGroups()
	if err != nil {
		return fmt.Errorf("GetTokenGroups: %w", err)
	}
	for _, g := range groups.AllGroups() {
		if g.Sid.Equals(jobSID) && g.Attributes&windows.SE_GROUP_ENABLED != 0 {
			return nil
		}
	}
	return fmt.Errorf("the run's own SID is missing: %w", errSandboxIdentityUnexpected)
}

// ownWhatTheRunCreates makes the per-job SID the owner of everything a run
// creates, in place of the token's user.
//
// Windows lets the owner of an object read and change its permissions whatever
// they say. The user is Local Service, which other services run as, so they could
// open a run's files to themselves. An entry for OWNER RIGHTS would take that
// away, but where a folder passes one on, Windows refuses to create anything that
// comes with permissions of its own. Python does that for every temporary folder,
// with permissions that name the owner, and only a restricting SID can be an
// owner that gets in.
func ownWhatTheRunCreates(token windows.Token, jobSID *windows.SID) error {
	owner := struct{ Owner *windows.SID }{Owner: jobSID} // TOKEN_OWNER
	err := windows.SetTokenInformation(token, windows.TokenOwner,
		(*byte)(unsafe.Pointer(&owner)), uint32(unsafe.Sizeof(owner)))
	runtime.KeepAlive(jobSID)
	if err != nil {
		return fmt.Errorf("SetTokenInformation(TokenOwner): %w", err)
	}
	return nil
}

// restrictSandboxToken derives the sandbox token from cur. agentSID is the
// agent's own account.
func restrictSandboxToken(cur windows.Token, agentSID string, jobSID *windows.SID) (windows.Token, error) {
	var disable []windows.SIDAndAttributes
	for _, wk := range []windows.WELL_KNOWN_SID_TYPE{
		windows.WinBuiltinAdministratorsSid,
		windows.WinBuiltinPowerUsersSid,
		windows.WinBuiltinBackupOperatorsSid,
		windows.WinBuiltinAccountOperatorsSid,
		windows.WinBuiltinSystemOperatorsSid,
	} {
		sid, err := windows.CreateWellKnownSid(wk)
		if err != nil {
			return 0, fmt.Errorf("CreateWellKnownSid(%d): %w", wk, err)
		}
		disable = append(disable, windows.SIDAndAttributes{Sid: sid})
	}

	var restrict []windows.SIDAndAttributes
	for _, wk := range []windows.WELL_KNOWN_SID_TYPE{
		windows.WinWorldSid,             // Everyone (S-1-1-0)
		windows.WinBuiltinUsersSid,      // BUILTIN\Users (S-1-5-32-545)
		windows.WinAuthenticatedUserSid, // Authenticated Users (S-1-5-11)
		windows.WinRestrictedCodeSid,    // RESTRICTED (S-1-5-12)
	} {
		sid, err := windows.CreateWellKnownSid(wk)
		if err != nil {
			return 0, fmt.Errorf("CreateWellKnownSid(%d): %w", wk, err)
		}
		restrict = append(restrict, windows.SIDAndAttributes{Sid: sid})
	}
	groups, err := cur.GetTokenGroups()
	if err != nil {
		return 0, fmt.Errorf("GetTokenGroups: %w", err)
	}
	jobSIDIsGroup := false
	for _, g := range groups.AllGroups() {
		if g.Sid == nil {
			continue
		}
		if g.Attributes&windows.SE_GROUP_LOGON_ID != 0 {
			restrict = append(restrict, windows.SIDAndAttributes{Sid: g.Sid})
		}
		jobSIDIsGroup = jobSIDIsGroup || g.Sid.Equals(jobSID)
	}
	restrict = append(restrict, windows.SIDAndAttributes{Sid: jobSID})

	var restricted windows.Token
	r1, _, callErr := procCreateRestrictedToken.Call(
		uintptr(cur),
		uintptr(disableMaxPrivilege),
		uintptr(len(disable)),
		uintptr(unsafe.Pointer(&disable[0])),
		0,
		0,
		uintptr(len(restrict)),
		uintptr(unsafe.Pointer(&restrict[0])),
		uintptr(unsafe.Pointer(&restricted)),
	)
	runtime.KeepAlive(disable)
	runtime.KeepAlive(restrict)
	if r1 == 0 {
		return 0, fmt.Errorf("CreateRestrictedToken: %w", callErr)
	}

	lowSID, err := windows.StringToSid(lowIntegritySIDText)
	if err != nil {
		restricted.Close()
		return 0, fmt.Errorf("StringToSid(Low): %w", err)
	}
	tml := windows.Tokenmandatorylabel{
		Label: windows.SIDAndAttributes{
			Sid:        lowSID,
			Attributes: windows.SE_GROUP_INTEGRITY,
		},
	}
	// The documented length of a TOKEN_MANDATORY_LABEL argument is the structure
	// plus the SID it points at (Chromium's sandbox passes the same), so the
	// structure is placed at the start of a buffer of that size.
	tmlBuf := make([]byte, uint32(unsafe.Sizeof(tml))+uint32(lowSID.Len()))
	*(*windows.Tokenmandatorylabel)(unsafe.Pointer(&tmlBuf[0])) = tml
	if err := windows.SetTokenInformation(restricted, windows.TokenIntegrityLevel,
		&tmlBuf[0], uint32(len(tmlBuf))); err != nil {
		restricted.Close()
		return 0, fmt.Errorf("SetTokenInformation(TokenIntegrityLevel): %w", err)
	}
	runtime.KeepAlive(lowSID)

	// Only a group of the token can be an owner. The token of an agent somebody
	// runs by hand cannot be given one, and what its runs create stays that
	// person's.
	if jobSIDIsGroup {
		if err := ownWhatTheRunCreates(restricted, jobSID); err != nil {
			restricted.Close()
			return 0, err
		}
	}

	// What the run creates (its process, its threads, their tokens) is opened
	// to the per-job SID, not to one that every sandboxed run carries: one run
	// could then open another's process.
	var daclText strings.Builder
	daclText.WriteString("D:(A;;GA;;;SY)(A;;GA;;;BA)")
	if !strings.EqualFold(agentSID, "S-1-5-18") && !strings.EqualFold(agentSID, "S-1-5-32-544") {
		daclText.WriteString("(A;;GA;;;")
		daclText.WriteString(agentSID)
		daclText.WriteString(")")
	}
	daclText.WriteString("(A;;GA;;;")
	daclText.WriteString(jobSID.String())
	daclText.WriteString(")")
	sd, err := windows.SecurityDescriptorFromString(daclText.String())
	if err != nil {
		restricted.Close()
		return 0, fmt.Errorf("build token default DACL: %w", err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		restricted.Close()
		return 0, fmt.Errorf("read token default DACL: %w", err)
	}
	tdd := struct {
		DefaultDacl *windows.ACL
	}{DefaultDacl: dacl}
	if err := windows.SetTokenInformation(restricted, windows.TokenDefaultDacl,
		(*byte)(unsafe.Pointer(&tdd)), uint32(unsafe.Sizeof(tdd))); err != nil {
		restricted.Close()
		return 0, fmt.Errorf("SetTokenInformation(TokenDefaultDacl): %w", err)
	}
	runtime.KeepAlive(sd)

	return restricted, nil
}

// sandboxWindowsEnv builds a sanitized environment for a Windows sandboxed
// script: keeps essential OS variables, redirects TEMP/TMP/profile to jobDir,
// and strips agent RMM_* settings.
func sandboxWindowsEnv(jobDir string, spec scriptSpec) []string {
	parent := os.Environ()
	allow := []string{
		"SystemRoot", "WINDIR", "SystemDrive", "ComSpec", "PATHEXT", "PATH",
		"OS", "PROCESSOR_ARCHITECTURE", "NUMBER_OF_PROCESSORS",
		"ProgramFiles", "ProgramFiles(x86)", "ProgramW6432",
		"CommonProgramFiles", "CommonProgramFiles(x86)", "CommonProgramW6432",
		"ProgramData", "PUBLIC", "PSModulePath", "ALLUSERSPROFILE", "COMPUTERNAME",
	}
	env := make([]string, 0, len(allow)+len(spec.Env)+8)
	for _, key := range allow {
		if v, ok := envLookup(parent, key, true); ok && v != "" {
			env = append(env, key+"="+v)
		}
	}
	env = append(env,
		"TEMP="+jobDir,
		"TMP="+jobDir,
		"USERPROFILE="+jobDir,
		"LOCALAPPDATA="+jobDir,
		"APPDATA="+jobDir,
		moduleCacheVariable+"="+moduleCacheIn(jobDir),
	)
	if vol := filepath.VolumeName(jobDir); vol != "" {
		env = append(env, "HOMEDRIVE="+vol, "HOMEPATH="+strings.TrimPrefix(jobDir, vol))
	}
	if spec.Shell == "python" {
		env = append(env, "PYTHONIOENCODING=utf-8")
	}
	env = append(env, spec.Env...)
	return env
}

// prepareSandboxedRun builds a restricted, Low Integrity, Job-Object-contained
// worker process on Windows (RFC #349 Phase 2). Fails closed on any error.
func prepareSandboxedRun(ctx context.Context, spec scriptSpec) (*preparedScript, int, error) {
	if spec.Network == protocol.SandboxNetworkNone {
		return nil, -1, fmt.Errorf("network: none isolation is only supported on Linux agents (this device runs windows)")
	}
	if spec.Network != "" {
		return nil, 2, fmt.Errorf("unsupported sandbox network mode %q", spec.Network)
	}
	if spec.ReadOnlyRoot {
		return nil, -1, fmt.Errorf("sandbox_readonly_root is only supported on Linux agents (this device runs windows)")
	}
	jobSID, err := newJobSandboxSID()
	if err != nil {
		return nil, -1, fmt.Errorf("cannot generate sandbox identity: %w", err)
	}
	token, currentUserSID, err := createWindowsSandboxToken(jobSID)
	if err != nil {
		return nil, -1, fmt.Errorf("sandboxed execution unavailable: %w", err)
	}
	desktop, err := newSandboxDesktop(token, jobSID)
	if err != nil {
		token.Close()
		return nil, -1, fmt.Errorf("sandboxed execution unavailable: %w", err)
	}
	base, err := windowsSandboxBase(currentUserSID)
	if err != nil {
		desktop.close()
		token.Close()
		return nil, -1, fmt.Errorf("sandboxed execution unavailable: %w", err)
	}
	jobDir, err := os.MkdirTemp(base, "openrmm-sandbox-*")
	if err != nil {
		desktop.close()
		token.Close()
		return nil, -1, fmt.Errorf("cannot create sandbox temp directory: %w", err)
	}
	cleanupAll := func() {
		desktop.close()
		token.Close()
		removeSandboxDir(jobDir)
	}
	if err := lockWindowsSandboxDir(jobDir, currentUserSID, jobSID.String()); err != nil {
		cleanupAll()
		return nil, -1, fmt.Errorf("sandboxed execution unavailable: %w", err)
	}
	giveModuleCache(jobDir)
	script := spec.Script
	if spec.Shell == "powershell" && spec.ConstrainedLanguage {
		script = constrainedLanguagePrefix + script
	}
	binPath, argv, _, rmStage, code, err := resolveShellCommand(spec.Shell, script, jobDir, len(spec.Env))
	if err != nil {
		cleanupAll()
		return nil, code, err
	}
	cmd := exec.CommandContext(ctx, binPath, argv[1:]...)
	cmd.Dir = jobDir
	cmd.Env = sandboxWindowsEnv(jobDir, spec)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Token:         syscall.Token(token),
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
	cont, err := containScript(cmd, true)
	if err != nil {
		rmStage()
		cleanupAll()
		return nil, -1, fmt.Errorf("sandboxed execution unavailable: %w", err)
	}
	cleanup := func() {
		cont.release()
		rmStage()
		cleanupAll()
	}
	return &preparedScript{cmd: cmd, cont: cont, cleanup: cleanup}, 0, nil
}
