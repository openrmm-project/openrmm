package main

import (
	"fmt"
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	trustedInstallerSIDText = "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"

	// Rights to change a file or to put another in its place.
	windowsFileWriteMask = windows.FILE_WRITE_DATA |
		windows.FILE_APPEND_DATA |
		windows.FILE_WRITE_EA |
		windows.FILE_WRITE_ATTRIBUTES |
		windows.DELETE |
		windows.WRITE_DAC |
		windows.WRITE_OWNER |
		windows.GENERIC_WRITE |
		windows.GENERIC_ALL

	// fileDeleteChild (FILE_DELETE_CHILD) lets its holder delete or rename any
	// entry of a directory, whatever the entry's own permissions say.
	fileDeleteChild = 0x40

	// Rights to take an existing entry out of a directory, or the directory
	// itself out of its path. Adding entries is not among them: Windows lets
	// every user add folders to C:\ and to C:\ProgramData.
	windowsDirSwapMask = fileDeleteChild |
		windows.DELETE |
		windows.WRITE_DAC |
		windows.WRITE_OWNER |
		windows.GENERIC_ALL
)

var procGetAce = sandboxAdvapi32.NewProc("GetAce")

type winACLHeader struct {
	AclRevision byte
	Sbz1        byte
	AclSize     uint16
	AceCount    uint16
	Sbz2        uint16
}

type winAccessAllowedACE struct {
	AceType  byte
	AceFlags byte
	AceSize  uint16
	Mask     uint32
	SidStart uint32
}

// ACE types (winnt.h).
const (
	aceAllowed        = 0x0
	aceDenied         = 0x1
	aceDeniedObject   = 0x6
	aceAllowedCB      = 0x9
	aceDeniedCB       = 0xA
	aceDeniedCBObject = 0xC
	aceInheritOnly    = 0x08
)

// openNoFollow opens path itself: a symbolic link, a junction or any other
// reparse point is opened as such, never what it names. It returns the file
// attributes along with the handle.
func openNoFollow(path string, access uint32) (windows.Handle, uint32, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, err
	}
	h, err := windows.CreateFile(name, access,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return 0, 0, &os.PathError{Op: "open", Path: path, Err: err}
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		windows.CloseHandle(h)
		return 0, 0, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	return h, info.FileAttributes, nil
}

// onlyPrivilegedMay checks that the object belongs to SYSTEM, Administrators or
// TrustedInstaller, and that nobody else holds a right of mask on it. An entry
// of a kind it cannot read counts as a grant: a rule nobody checked is not a
// rule that grants nothing.
func onlyPrivilegedMay(h windows.Handle, mask uint32) error {
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("has a security descriptor that cannot be read: %w", err)
	}
	return descriptorOnlyPrivilegedMay(sd, mask)
}

func descriptorOnlyPrivilegedMay(sd *windows.SECURITY_DESCRIPTOR, mask uint32) error {
	defer runtime.KeepAlive(sd)
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return fmt.Errorf("has an owner that cannot be verified")
	}
	if !isPrivilegedWindowsSID(owner) {
		return fmt.Errorf("is owned by %s; must be owned by SYSTEM or Administrators", owner.String())
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return fmt.Errorf("has no DACL")
	}
	hdr := (*winACLHeader)(unsafe.Pointer(dacl))
	for i := uint16(0); i < hdr.AceCount; i++ {
		var ace *winAccessAllowedACE
		r, _, callErr := procGetAce.Call(uintptr(unsafe.Pointer(dacl)), uintptr(i), uintptr(unsafe.Pointer(&ace)))
		if r == 0 || ace == nil {
			return fmt.Errorf("has a DACL entry %d that cannot be read: %w", i, callErr)
		}
		if ace.AceFlags&aceInheritOnly != 0 {
			continue // it is about what is created below, not about this object
		}
		switch ace.AceType {
		case aceDenied, aceDeniedObject, aceDeniedCB, aceDeniedCBObject:
			continue
		case aceAllowed, aceAllowedCB:
			if ace.Mask&mask == 0 {
				continue
			}
			sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
			if !isPrivilegedWindowsSID(sid) {
				return fmt.Errorf("grants write access to non-privileged SID %s", sid.String())
			}
		default:
			return fmt.Errorf("has a DACL entry of a type (%d) this agent does not verify", ace.AceType)
		}
	}
	return nil
}

func isPrivilegedWindowsSID(sid *windows.SID) bool {
	if sid == nil {
		return false
	}
	if sid.IsWellKnown(windows.WinLocalSystemSid) || sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
		return true
	}
	return sid.String() == trustedInstallerSIDText
}
