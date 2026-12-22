//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// openPolicyFile opens policy.json for reading after making sure that no
// unprivileged local user or sandboxed script could have written it. The checks
// are made on the open file, and that is the file that is read, so nothing can
// be put in its place in between.
//
// When the agent runs as LocalSystem, the file must belong to SYSTEM,
// Administrators or TrustedInstaller with no write entry for anybody else, and
// nobody else may be able to move it, or a directory above it, out of the way:
// a missing file means the default policy. None of them may be a link.
func openPolicyFile(path string) (*os.File, error) {
	h, attrs, err := openNoFollow(path, windows.GENERIC_READ)
	if err != nil {
		return nil, err
	}
	if err := verifyOpenPolicyFile(h, attrs, path); err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

func verifyOpenPolicyFile(h windows.Handle, attrs uint32, path string) error {
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("policy file %s must not be a reparse point", path)
	}
	if attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return fmt.Errorf("policy file %s must be a regular file", path)
	}
	if kind, err := windows.GetFileType(h); err != nil || kind != windows.FILE_TYPE_DISK {
		return fmt.Errorf("policy file %s must be a regular file", path)
	}
	if !runningAsLocalSystem() {
		return nil
	}
	if err := onlyPrivilegedMay(h, windowsFileWriteMask); err != nil {
		return fmt.Errorf("policy file %s %w", path, err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	for dir := filepath.Dir(abs); ; dir = filepath.Dir(dir) {
		root := dir == filepath.Dir(dir)
		if err := verifyPolicyDirectory(dir, root); err != nil {
			return fmt.Errorf("policy directory %s %w", dir, err)
		}
		if root {
			return nil
		}
	}
}

// verifyPolicyDirectory checks one directory above the policy file. The root of
// a volume cannot be renamed or deleted, and some volumes grant Modify on it to
// every user, so the right to delete it says nothing there.
func verifyPolicyDirectory(dir string, root bool) error {
	h, attrs, err := openNoFollow(dir, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		return fmt.Errorf("cannot be inspected: %w", err)
	}
	defer windows.CloseHandle(h)
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("must not be a reparse point; point the agent at the real path with -policy-file")
	}
	mask := uint32(windowsDirSwapMask)
	if root {
		mask &^= windows.DELETE
	}
	return onlyPrivilegedMay(h, mask)
}
