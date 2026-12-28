//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/p1ngu/rmm/internal/protocol"
)

// The Windows Installer service runs as SYSTEM and does what a package says on
// behalf of whoever asks, by who the caller is. The package below asks it to
// write a file only SYSTEM and Administrators may create. An elevated script is
// the control and must get it written; a sandboxed one must not, by the program
// or by the installer's own interface.
func TestSandboxedWindowsRunCannotInstallAPackage(t *testing.T) {
	protected := t.TempDir()
	if err := restrictAgentDir(protected); err != nil {
		t.Fatal(err)
	}
	// Everybody may read the packages: what is under test is who installs them.
	programData, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	if err != nil {
		t.Fatal(err)
	}
	public, err := os.MkdirTemp(programData, "openrmm-installer-test-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(public) })
	setTestSecurity(t, public, "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;WD)(A;OICI;0x1200a9;;;RC)")

	routes := []string{"program", "interface"}
	marker := func(route, mode string) string {
		return filepath.Join(protected, route+"-"+mode+".txt")
	}
	install := func(mode string) {
		packages := map[string]string{}
		for _, route := range routes {
			packages[route] = filepath.Join(public, route+"-"+mode+".msi")
			writeProbePackage(t, packages[route], marker(route, mode))
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		code, stdout, stderr := runScriptSpec(ctx, scriptSpec{Shell: "powershell", Mode: mode, Script: fmt.Sprintf(`$log = Join-Path $env:TEMP "openrmm-installer-test-$PID.log"
try {
  $p = Start-Process msiexec.exe -ArgumentList ('/i "%s" /qn /norestart ALLUSERS=1 /l*v "' + $log + '"') -NoNewWindow -Wait -PassThru
  Write-Output ('PROGRAM=' + $p.ExitCode)
} catch { Write-Output ('PROGRAM=' + $_.Exception.Message) }
Get-Content -LiteralPath $log -Tail 12 -ErrorAction SilentlyContinue
Remove-Item -LiteralPath $log -ErrorAction SilentlyContinue
try {
  $installer = New-Object -ComObject WindowsInstaller.Installer
  $installer.UILevel = 2
  $installer.InstallProduct('%s', 'ALLUSERS=1')
  Write-Output 'INTERFACE=done'
} catch { Write-Output ('INTERFACE=' + $_.Exception.Message) }
exit 0`, packages["program"], packages["interface"])})
		t.Logf("%s: code=%d stdout=%q stderr=%q", mode, code, stdout, stderr)
		if code != 0 || !strings.Contains(stdout, "PROGRAM=") || !strings.Contains(stdout, "INTERFACE=") {
			t.Fatalf("the %s script did not try both ways: code=%d stdout=%q stderr=%q", mode, code, stdout, stderr)
		}
	}
	install(protocol.ExecSandboxed)
	install(protocol.ExecElevated)
	for _, route := range routes {
		if _, err := os.Stat(marker(route, protocol.ExecElevated)); err != nil {
			t.Errorf("control: an elevated script did not write its file by the %s: %v", route, err)
		}
		if _, err := os.Stat(marker(route, protocol.ExecSandboxed)); err == nil {
			t.Errorf("a sandboxed script had the Windows Installer service write a protected file by the %s", route)
		}
	}
}

// writeProbePackage writes a Windows Installer package that installs nothing:
// its one action, run by the service as itself, creates the file marker. It is
// not registered as a product, so it leaves nothing to remove.
func writeProbePackage(t *testing.T, path, marker string) {
	t.Helper()
	// The installer wants a handle used and closed on the thread that opened it.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	msi := windows.NewLazySystemDLL("msi.dll")
	var kept []*uint16 // what the calls below point at, until the last of them
	defer func() { runtime.KeepAlive(kept) }()
	text := func(s string) uintptr {
		p, err := windows.UTF16PtrFromString(s)
		if err != nil {
			t.Fatal(err)
		}
		kept = append(kept, p)
		return uintptr(unsafe.Pointer(p))
	}
	// For calls that take no address of a variable here: only Call itself keeps
	// one in place when the stack grows.
	call := func(name string, args ...uintptr) {
		t.Helper()
		if r, _, _ := msi.NewProc(name).Call(args...); r != 0 {
			t.Fatalf("%s: %v", name, windows.Errno(r))
		}
	}
	// MSIHANDLE is 32 bits wide on every system.
	var db uint32
	const createPackage = 3 // MSIDBOPEN_CREATE
	if r, _, _ := msi.NewProc("MsiOpenDatabaseW").Call(text(path), createPackage, uintptr(unsafe.Pointer(&db))); r != 0 {
		t.Fatalf("MsiOpenDatabaseW: %v", windows.Errno(r))
	}
	defer msi.NewProc("MsiCloseHandle").Call(uintptr(db))

	guid := func() string {
		g, err := windows.GenerateGUID()
		if err != nil {
			t.Fatal(err)
		}
		return strings.ToUpper(g.String())
	}
	comspec := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	statements := []string{
		"CREATE TABLE `Property` (`Property` CHAR(72) NOT NULL, `Value` LONGCHAR NOT NULL LOCALIZABLE PRIMARY KEY `Property`)",
		"CREATE TABLE `Directory` (`Directory` CHAR(72) NOT NULL, `Directory_Parent` CHAR(72), `DefaultDir` CHAR(255) NOT NULL LOCALIZABLE PRIMARY KEY `Directory`)",
		"CREATE TABLE `Component` (`Component` CHAR(72) NOT NULL, `ComponentId` CHAR(38), `Directory_` CHAR(72) NOT NULL, `Attributes` SHORT NOT NULL, `Condition` CHAR(255), `KeyPath` CHAR(72) PRIMARY KEY `Component`)",
		"CREATE TABLE `Feature` (`Feature` CHAR(38) NOT NULL, `Feature_Parent` CHAR(38), `Title` CHAR(64) LOCALIZABLE, `Description` CHAR(255) LOCALIZABLE, `Display` SHORT, `Level` SHORT NOT NULL, `Directory_` CHAR(72), `Attributes` SHORT NOT NULL PRIMARY KEY `Feature`)",
		"CREATE TABLE `FeatureComponents` (`Feature_` CHAR(38) NOT NULL, `Component_` CHAR(72) NOT NULL PRIMARY KEY `Feature_`, `Component_`)",
		"CREATE TABLE `File` (`File` CHAR(72) NOT NULL, `Component_` CHAR(72) NOT NULL, `FileName` CHAR(255) NOT NULL LOCALIZABLE, `FileSize` LONG NOT NULL, `Version` CHAR(72), `Language` CHAR(20), `Attributes` SHORT, `Sequence` SHORT NOT NULL PRIMARY KEY `File`)",
		"CREATE TABLE `Media` (`DiskId` SHORT NOT NULL, `LastSequence` SHORT NOT NULL, `DiskPrompt` CHAR(64) LOCALIZABLE, `Cabinet` CHAR(255), `VolumeLabel` CHAR(32), `Source` CHAR(72) PRIMARY KEY `DiskId`)",
		"CREATE TABLE `CustomAction` (`Action` CHAR(72) NOT NULL, `Type` SHORT NOT NULL, `Source` CHAR(72), `Target` LONGCHAR PRIMARY KEY `Action`)",
		"CREATE TABLE `InstallExecuteSequence` (`Action` CHAR(72) NOT NULL, `Condition` CHAR(255), `Sequence` SHORT PRIMARY KEY `Action`)",
		"INSERT INTO `Property` (`Property`, `Value`) VALUES ('ProductCode', '" + guid() + "')",
		"INSERT INTO `Property` (`Property`, `Value`) VALUES ('ProductName', 'OpenRMM sandbox test')",
		"INSERT INTO `Property` (`Property`, `Value`) VALUES ('ProductVersion', '1.0.0')",
		"INSERT INTO `Property` (`Property`, `Value`) VALUES ('ProductLanguage', '1033')",
		"INSERT INTO `Property` (`Property`, `Value`) VALUES ('Manufacturer', 'OpenRMM')",
		"INSERT INTO `Directory` (`Directory`, `Directory_Parent`, `DefaultDir`) VALUES ('TARGETDIR', '', 'SourceDir')",
		"INSERT INTO `Feature` (`Feature`, `Level`, `Attributes`) VALUES ('Main', 1, 0)",
		// 34: a command line, from a directory; 1024 and 2048: in the
		// installation proper and as the service, not as the caller.
		"INSERT INTO `CustomAction` (`Action`, `Type`, `Source`, `Target`) VALUES ('Probe', 3106, 'TARGETDIR', '\"" + comspec + "\" /c echo x> \"" + marker + "\"')",
	}
	for i, action := range []string{"CostInitialize", "FileCost", "CostFinalize", "InstallValidate", "InstallInitialize", "Probe", "InstallFinalize"} {
		statements = append(statements, fmt.Sprintf("INSERT INTO `InstallExecuteSequence` (`Action`, `Sequence`) VALUES ('%s', %d)", action, (i+1)*100))
	}
	for _, sql := range statements {
		var view uint32
		if r, _, _ := msi.NewProc("MsiDatabaseOpenViewW").Call(uintptr(db), text(sql), uintptr(unsafe.Pointer(&view))); r != 0 {
			t.Fatalf("%s: %v", sql, windows.Errno(r))
		}
		if r, _, _ := msi.NewProc("MsiViewExecute").Call(uintptr(view), 0); r != 0 {
			t.Fatalf("%s: %v", sql, windows.Errno(r))
		}
		call("MsiCloseHandle", uintptr(view))
	}

	const (
		typeLong, typeText               = 3, 30        // VT_I4, VT_LPSTR
		template, revision, pages, words = 7, 9, 14, 15 // PID_TEMPLATE, PID_REVNUMBER, PID_PAGECOUNT, PID_WORDCOUNT
	)
	var summary uint32
	if r, _, _ := msi.NewProc("MsiGetSummaryInformationW").Call(uintptr(db), 0, 4, uintptr(unsafe.Pointer(&summary))); r != 0 {
		t.Fatalf("MsiGetSummaryInformationW: %v", windows.Errno(r))
	}
	call("MsiSummaryInfoSetPropertyW", uintptr(summary), template, typeText, 0, 0, text("Intel;1033"))
	call("MsiSummaryInfoSetPropertyW", uintptr(summary), revision, typeText, 0, 0, text(guid()))
	call("MsiSummaryInfoSetPropertyW", uintptr(summary), pages, typeLong, 200, 0, 0)
	call("MsiSummaryInfoSetPropertyW", uintptr(summary), words, typeLong, 2, 0, 0)
	call("MsiSummaryInfoPersist", uintptr(summary))
	call("MsiCloseHandle", uintptr(summary))
	call("MsiDatabaseCommit", uintptr(db))
}
