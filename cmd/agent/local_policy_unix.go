//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// openPolicyFile opens policy.json for reading after making sure that no
// unprivileged local user or sandboxed script could have written it. The checks
// are made on the open file, and that is the file that is read, so nothing can
// be put in its place in between.
//
// When running as root, the file must belong to root and be writable by nobody
// else, and so must its directory. Every directory above must be root's as
// well: whoever can write to one of them can move the whole path aside, and a
// missing file means the default policy. Higher up a shared directory with the
// sticky bit is fine, because nobody can rename there what is not theirs.
func openPolicyFile(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		if info, lerr := os.Lstat(path); lerr == nil && !info.Mode().IsRegular() {
			return nil, notARegularPolicyFile(path)
		}
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	if err := verifyOpenPolicyFile(f, path); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func notARegularPolicyFile(path string) error {
	return fmt.Errorf("policy file %s must be a regular file, not a symlink or special file", path)
}

func verifyOpenPolicyFile(f *os.File, path string) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return notARegularPolicyFile(path)
	}
	if os.Geteuid() != 0 {
		return nil
	}
	if err := onlyRootMayWrite(info, false); err != nil {
		return fmt.Errorf("policy file %s %w", path, err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	// The path as written, and where it leads: a link on the way (/etc is one on
	// macOS) is as trustworthy as the directory it sits in and the one it names.
	real, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return err
	}
	for _, start := range []string{filepath.Dir(abs), real} {
		for dir := start; ; dir = filepath.Dir(dir) {
			info, err := os.Stat(dir)
			if err != nil {
				return err
			}
			if err := onlyRootMayWrite(info, dir != start); err != nil {
				return fmt.Errorf("policy directory %s %w", dir, err)
			}
			if dir == filepath.Dir(dir) {
				break
			}
		}
	}
	return nil
}

// onlyRootMayWrite checks the owner and the mode. A shared directory with the
// sticky bit passes when stickyIsFine.
func onlyRootMayWrite(info os.FileInfo, stickyIsFine bool) error {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("has an owner that cannot be verified")
	}
	if st.Uid != 0 {
		return fmt.Errorf("is owned by uid %d, must be owned by root", st.Uid)
	}
	if info.Mode().Perm()&0o022 != 0 && !(stickyIsFine && info.Mode()&os.ModeSticky != 0) {
		return fmt.Errorf("is writable by group or others (mode %04o)", info.Mode().Perm())
	}
	return nil
}
