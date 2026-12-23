//go:build linux

package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// What the Linux helper does for a sandboxed run, in this order, while it still
// holds root: make the filesystem read-only when the endpoint's policy asks for
// it, then give up everything root was. Doing the second part here rather than
// leaving it to the kernel at fork is what lets the first part happen at all
// (mounting needs root), and it makes the drop explicit and checked instead of
// assumed.

// configureSandboxIdentity hands the account to the helper, which changes to it
// itself after its setup. Without an account (the agent is not root) the run
// stays as the agent's own unprivileged user.
func configureSandboxIdentity(_ *exec.Cmd, cfg *sandboxExecConfig, acc *sandboxAccount) {
	if acc == nil {
		return
	}
	cfg.Identity = &sandboxIdentity{UID: acc.uid, GID: acc.gid}
}

// applyReadOnlyRootNamespace gives the run a mount namespace of its own, so
// what the helper mounts never reaches the agent's or the host's view.
func applyReadOnlyRootNamespace(cmd *exec.Cmd) error {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Cloneflags |= syscall.CLONE_NEWNS
	return nil
}

// applyHelperIsolation runs inside the -sandbox-exec helper, before it executes
// the script, on the thread runSandboxExec pinned: capabilities, ids and the
// exec itself are per thread, and all of them have to be this one's.
func applyHelperIsolation(cfg sandboxExecConfig) error {
	if cfg.ReadOnlyRoot {
		if os.Geteuid() != 0 {
			return errors.New("a read-only root needs the helper to start as root")
		}
		if err := makeFilesystemReadOnly(cfg.JobDir, cfg.Identity); err != nil {
			return fmt.Errorf("read-only root: %w", err)
		}
	}
	if cfg.Identity != nil {
		if err := dropAllPrivileges(*cfg.Identity); err != nil {
			return fmt.Errorf("dropping privileges: %w", err)
		}
	}
	return nil
}

// makeFilesystemReadOnly turns every mount the helper can see read-only, then
// opens the run's own directory to it again.
func makeFilesystemReadOnly(jobDir string, owner *sandboxIdentity) error {
	if jobDir == "" || owner == nil {
		return errors.New("the run has no directory or no account")
	}
	// Without this the changes below would propagate to the namespace this one
	// was copied from, and the whole host would lose write access.
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("cannot make the mount tree private: %w", err)
	}
	if err := remountTreeReadOnly(); err != nil {
		return err
	}
	// A bind mount of its own directory is a mount of its own, which is what
	// lets it be read-write while the filesystem around it is not.
	if err := unix.Mount(jobDir, jobDir, "", unix.MS_BIND, ""); err != nil {
		return fmt.Errorf("cannot bind %s: %w", jobDir, err)
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(jobDir, &fs); err != nil {
		return fmt.Errorf("cannot read the mount options of %s: %w", jobDir, err)
	}
	if err := unix.Mount("", jobDir, "", writableMountFlags(int64(fs.Flags)), ""); err != nil {
		return fmt.Errorf("cannot open %s for writing: %w", jobDir, err)
	}
	// The helper started in the directory below the new mount, where the
	// filesystem is read-only: a script would fail to write to a relative path.
	if err := unix.Chdir(jobDir); err != nil {
		return fmt.Errorf("cannot enter %s: %w", jobDir, err)
	}
	uid, err := unixIDToInt(owner.UID)
	if err != nil {
		return err
	}
	gid, err := unixIDToInt(owner.GID)
	if err != nil {
		return err
	}
	if err := os.Chown(".", uid, gid); err != nil {
		return fmt.Errorf("cannot hand %s to the run: %w", jobDir, err)
	}
	return nil
}

// writableMountFlags are the flags that open a bind mount for writing. A remount
// replaces the options of the mount, so those the administrator chose for the
// filesystem the directory is on (/tmp with noexec, for one) are repeated. have
// is what statfs reports, whose ST_ bits for these are the MS_ ones.
func writableMountFlags(have int64) uintptr {
	keep := uintptr(have) & (unix.MS_NOEXEC | unix.MS_NOATIME | unix.MS_NODIRATIME)
	if have&0x2000 != 0 { // ST_NOSYMFOLLOW
		keep |= 0x100 // MS_NOSYMFOLLOW
	}
	return unix.MS_REMOUNT | unix.MS_BIND | unix.MS_NOSUID | unix.MS_NODEV | keep
}

// remountTreeReadOnly makes every mount of the tree read-only: with one call
// where the kernel has mount_setattr (5.12), and mount by mount where it does
// not.
func remountTreeReadOnly() error {
	err := unix.MountSetattr(unix.AT_FDCWD, "/", unix.AT_RECURSIVE, &unix.MountAttr{Attr_set: unix.MOUNT_ATTR_RDONLY})
	if err == nil {
		return nil
	}
	if !errors.Is(err, unix.ENOSYS) && !errors.Is(err, unix.EINVAL) {
		return fmt.Errorf("cannot make the tree read-only: %w", err)
	}
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return fmt.Errorf("cannot read the mount table: %w", err)
	}
	defer f.Close()
	mounts, err := parseMountInfo(f)
	if err != nil {
		return fmt.Errorf("cannot read the mount table: %w", err)
	}
	for _, m := range mounts {
		if m.flags&unix.MS_RDONLY != 0 {
			continue
		}
		// A mount point the path cannot reach (hidden under another mount, or
		// outside this root) is not one the script can reach either.
		err := unix.Mount("", m.target, "", unix.MS_REMOUNT|unix.MS_BIND|unix.MS_RDONLY|m.flags, "")
		if err != nil && !errors.Is(err, unix.ENOENT) {
			return fmt.Errorf("cannot make %s read-only: %w", m.target, err)
		}
	}
	return nil
}

// mountEntry is one mount of the table: where it is and the per-mount flags it
// has, which a remount has to repeat or it would clear them.
type mountEntry struct {
	target string
	flags  uintptr
}

// parseMountInfo reads /proc/self/mountinfo.
func parseMountInfo(f io.Reader) ([]mountEntry, error) {
	var out []mountEntry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 6 {
			continue
		}
		out = append(out, mountEntry{target: unescapeMountField(fields[4]), flags: mountFlagsFromOptions(fields[5])})
	}
	return out, sc.Err()
}

// unescapeMountField undoes the octal escapes the kernel writes for a space,
// tab, newline and backslash in a path.
func unescapeMountField(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+4 <= len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// mountFlagsFromOptions maps the per-mount options of a mountinfo line to the
// flags a remount passes back.
func mountFlagsFromOptions(opts string) uintptr {
	var flags uintptr
	for _, opt := range strings.Split(opts, ",") {
		switch opt {
		case "ro":
			flags |= unix.MS_RDONLY
		case "nosuid":
			flags |= unix.MS_NOSUID
		case "nodev":
			flags |= unix.MS_NODEV
		case "noexec":
			flags |= unix.MS_NOEXEC
		case "noatime":
			flags |= unix.MS_NOATIME
		case "nodiratime":
			flags |= unix.MS_NODIRATIME
		case "nosymfollow":
			flags |= 0x100 // MS_NOSYMFOLLOW, not named by every release of x/sys
		}
	}
	return flags
}

// dropAllPrivileges ends the helper's life as root. Every step is checked, and
// the last ones prove the result, because a sandbox that believes it dropped
// privileges and did not is worse than one that refuses to start.
func dropAllPrivileges(id sandboxIdentity) error {
	uid, err := unixIDToInt(id.UID)
	if err != nil {
		return err
	}
	gid, err := unixIDToInt(id.GID)
	if err != nil {
		return err
	}
	if uid == 0 || gid == 0 {
		return errors.New("refusing to run a sandboxed script as root")
	}
	// Past this point a later exec can not gain capabilities back: no file
	// capability and no set-uid program lifts the bounding set. A container that
	// does not let root edit it still gets the same result from the checks below,
	// so a refusal here is not fatal.
	for c := 0; c <= 63; c++ {
		if err := unix.Prctl(unix.PR_CAPBSET_DROP, uintptr(c), 0, 0, 0); err != nil &&
			!errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.EPERM) {
			return fmt.Errorf("cannot drop capability %d from the bounding set: %w", c, err)
		}
	}
	if err := unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0); err != nil && !errors.Is(err, unix.EINVAL) {
		return fmt.Errorf("cannot clear the ambient capabilities: %w", err)
	}
	// Keep-caps would let the capabilities survive the change of user.
	if err := unix.Prctl(unix.PR_SET_KEEPCAPS, 0, 0, 0, 0); err != nil {
		return fmt.Errorf("cannot turn keep-capabilities off: %w", err)
	}
	if err := unix.Setgroups(nil); err != nil {
		return fmt.Errorf("cannot clear the supplementary groups: %w", err)
	}
	if err := unix.Setresgid(gid, gid, gid); err != nil {
		return fmt.Errorf("cannot change group: %w", err)
	}
	if err := unix.Setresuid(uid, uid, uid); err != nil {
		return fmt.Errorf("cannot change user: %w", err)
	}
	// Changing user empties the permitted and effective sets but not the
	// inheritable one; write all three empty.
	if err := clearCapabilities(); err != nil {
		return err
	}
	return verifyUnprivileged(uid, gid)
}

// clearCapabilities empties the effective, permitted and inheritable sets of
// the calling thread.
func clearCapabilities() error {
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capset(&hdr, &data[0]); err != nil {
		return fmt.Errorf("cannot clear the capabilities: %w", err)
	}
	return nil
}

// verifyUnprivileged proves the helper is the account and nothing more.
func verifyUnprivileged(uid, gid int) error {
	if r, e, s := unix.Getresuid(); r != uid || e != uid || s != uid {
		return fmt.Errorf("user ids are %d/%d/%d, not %d", r, e, s, uid)
	}
	return verifyPowerless(gid)
}

// verifyPowerless proves the process has gid as its only group, cannot become
// root again and holds no capability.
func verifyPowerless(gid int) error {
	if r, e, s := unix.Getresgid(); r != gid || e != gid || s != gid {
		return fmt.Errorf("group ids are %d/%d/%d, not %d", r, e, s, gid)
	}
	if groups, err := unix.Getgroups(); err != nil || len(groups) != 0 {
		return fmt.Errorf("supplementary groups remain: %v (%v)", groups, err)
	}
	if err := unix.Setresuid(0, 0, 0); err == nil {
		return errors.New("the helper can still become root")
	}
	// This thread's, not the first thread's, which /proc/self names.
	raw, err := os.ReadFile("/proc/thread-self/status")
	if err != nil {
		return fmt.Errorf("cannot read the capability sets: %w", err)
	}
	if name, bad := nonEmptyCapabilitySet(string(raw)); bad {
		return fmt.Errorf("capability set %s is not empty", name)
	}
	return nil
}

// nonEmptyCapabilitySet reports the first of the effective, permitted,
// inheritable and ambient capability sets in a /proc/<pid>/status text that
// holds anything, or that the text does not have: a set that cannot be read is
// not an empty one. The ambient set may be missing, on a kernel before 4.3. The
// bounding set is left out on purpose: it only limits what a later exec could
// gain, and with no_new_privs and no root it gains nothing.
func nonEmptyCapabilitySet(status string) (string, bool) {
	seen := map[string]bool{}
	for _, line := range strings.Split(status, "\n") {
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		switch name {
		case "CapInh", "CapPrm", "CapEff", "CapAmb":
			value = strings.TrimSpace(value)
			if strings.Trim(value, "0") != "" {
				return name, true
			}
			seen[name] = value != ""
		}
	}
	for _, name := range []string{"CapInh", "CapPrm", "CapEff"} {
		if !seen[name] {
			return name, true
		}
	}
	return "", false
}
