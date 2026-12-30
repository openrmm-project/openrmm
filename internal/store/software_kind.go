package store

import (
	"regexp"
	"strings"
)

// ===================== Software classification =====================
//
// An agent reports everything its operating system lists as installed, which
// is not the same thing as the applications on the machine. macOS lists every
// bundle on the disk, several hundred of which are the operating system; dpkg
// and rpm list every package, most of them the distribution itself; Windows
// lists each runtime an installer left beside its application. On a real fleet
// that is close to three entries of plumbing for every one an operator would
// call software — and because every machine has the plumbing, a fleet-wide
// list ordered by install count is headed by it.
//
// softwareKind separates the two by a rule an operator can predict. A
// COMPONENT ships with, is signed as part of, or is maintained by the
// operating system, or is a library, runtime or driver that exists for other
// software to use. Everything else is an APPLICATION. Components are kept and
// can be shown; classifying an entry never drops it.
//
// It works from what every agent already reports (OS, name, publisher), so no
// agent has to be upgraded for it. That also bounds it: it knows conventions,
// not products, and holds no list of applications. Where a convention cannot
// tell, the entry stays an application, because hiding a real application is
// the worse of the two mistakes.

const (
	SoftwareApplication = "application"
	SoftwareComponent   = "component"
)

// appleSystemSigners are the names system_profiler gives Apple's own signature
// on what ships inside macOS. What Apple distributes through the App Store —
// its own applications included — carries "Apple Mac OS Application Signing"
// instead, and anything else carries a Developer ID; both stay applications.
var appleSystemSigners = map[string]bool{
	"software signing":       true,
	"macos software signing": true,
	"apple":                  true, // obtained_from, when a bundle lists no signer
}

// macTemplates are the unsigned applets macOS ships as templates for Automator
// and Script Editor. system_profiler finds them on every Mac, and they carry no
// signer to recognise them by, so they are the one place a name is listed.
var macTemplates = map[string]bool{
	"automator application stub":              true,
	"cocoa-applescript applet":                true,
	"droplet with settable properties":        true,
	"recursive file processing droplet":       true,
	"recursive image file processing droplet": true,
}

var (
	// A bundle with no display name is listed under its identifier
	// (com.apple.ctcategories, group.is.workflow): an extension or an app group,
	// never something a person launches.
	bundleIdentifier = regexp.MustCompile(`^(?:com|org|net|io|group|dev|edu|gov|co|app|me)(?:\.[A-Za-z0-9_-]+)+$`)
	// The helper bundles Chromium and Electron applications nest inside
	// themselves: "Slack Helper", "Slack Helper (Renderer)".
	macHelper = regexp.MustCompile(`(?i) helper(?: \([^)]*\))?$`)
	// "Security Update for Microsoft .NET Framework 4.5 (KB2737083)".
	windowsUpdateID = regexp.MustCompile(`(?i)\(kb\d{6,8}\)`)
	windowsDriver   = regexp.MustCompile(`(?i)\bdrivers?\b`)
)

// distroPublishers recognise a package maintained by the distribution itself:
// dpkg's Maintainer or rpm's Vendor. Those packages are the operating system
// and are kept current by its updates (Patches), unlike what was added from a
// vendor's own repository.
var distroPublishers = []string{
	"ubuntu", "debian", "canonical", "red hat", "redhat", "fedora", "centos",
	"rocky linux", "rocky enterprise", "almalinux", "suse", "amazon linux",
}

// Debian and RPM naming for what is built against or read rather than run.
// "dev" is deliberately absent: outside a distribution's own archive it names a
// release channel (microsoft-edge-dev) as often as development files, and the
// -dev packages of libraries are already caught by their lib prefix.
var packageDevTokens = map[string]bool{
	"devel": true, "dbg": true, "dbgsym": true, "doc": true, "docs": true, "headers": true,
}

// softwareKind classifies one inventory entry. os is the agent's GOOS value
// (windows, darwin, linux); an OS it does not know gets no rules, so every
// entry from it is an application.
func softwareKind(os, name, publisher string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	p := strings.ToLower(strings.TrimSpace(publisher))
	component := false
	switch os {
	case "darwin":
		component = appleSystemSigners[p] || macTemplates[n] ||
			bundleIdentifier.MatchString(strings.TrimSpace(name)) || macHelper.MatchString(n)
	case "linux":
		component = linuxComponent(n, p)
	case "windows":
		component = windowsComponent(n)
	}
	if component {
		return SoftwareComponent
	}
	return SoftwareApplication
}

func linuxComponent(name, publisher string) bool {
	for _, distro := range distroPublishers {
		if strings.Contains(publisher, distro) {
			return true
		}
	}
	// Third-party repositories follow the same naming, and a vendor's libraries
	// and headers are no more an application than the distribution's are. A name
	// beginning "libre" is left alone: it is how free software names applications
	// (LibreOffice, LibreWolf, LibreCAD), and the distribution's own libre2 and
	// libreadline were already caught by their maintainer above.
	if strings.HasPrefix(name, "lib") && !strings.HasPrefix(name, "libre") {
		return true
	}
	tokens := strings.Split(name, "-")
	for _, token := range tokens {
		if packageDevTokens[token] {
			return true
		}
	}
	// The shared halves of a split package: foo-common, foo-data, foo-libs.
	last := tokens[len(tokens)-1]
	return len(tokens) > 1 && (last == "common" || last == "data" || last == "libs")
}

func windowsComponent(name string) bool {
	switch {
	case strings.Contains(name, "redistributable"):
		return true
	case strings.HasPrefix(name, "microsoft visual c++") && strings.Contains(name, "runtime"):
		return true
	// The runtime, host, shared-framework and targeting-pack entries one .NET
	// install leaves behind. The SDK is a tool someone chose to install.
	case strings.HasPrefix(name, "microsoft .net sdk"):
		return false
	case strings.HasPrefix(name, "microsoft .net"),
		strings.HasPrefix(name, "microsoft asp.net core"),
		strings.HasPrefix(name, "microsoft windows desktop runtime"):
		return true
	case strings.Contains(name, "webview2 runtime"):
		return true
	case windowsUpdateID.MatchString(name),
		strings.HasPrefix(name, "update for "),
		strings.HasPrefix(name, "security update for "),
		strings.HasPrefix(name, "hotfix for "):
		return true
	}
	// "Realtek Audio Driver", "Windows Driver Package - …". Not as the first
	// word: "Driver Booster" is an application, and one worth seeing.
	if at := windowsDriver.FindStringIndex(name); at != nil && at[0] > 0 {
		return true
	}
	return false
}

// compareVersions orders two version strings the way a person reads them: runs
// of digits compare as numbers, everything else as text, so 10.2 follows 9.12.
// It is an ordering for display, not a statement about which release is newer:
// vendors do not share a scheme, and nothing relates "5.11.9 (10046)" to
// "7.2.51704" beyond how they sort.
func compareVersions(a, b string) int {
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		if isDigit(a[i]) && isDigit(b[j]) {
			si, sj := i, j
			for i < len(a) && isDigit(a[i]) {
				i++
			}
			for j < len(b) && isDigit(b[j]) {
				j++
			}
			na, nb := strings.TrimLeft(a[si:i], "0"), strings.TrimLeft(b[sj:j], "0")
			if len(na) != len(nb) {
				if len(na) < len(nb) {
					return -1
				}
				return 1
			}
			if c := strings.Compare(na, nb); c != 0 {
				return c
			}
			continue
		}
		ca, cb := lowerByte(a[i]), lowerByte(b[j])
		if ca != cb {
			// A number outranks text at the same position: 1.10 follows 1.x.
			if isDigit(a[i]) != isDigit(b[j]) {
				if isDigit(a[i]) {
					return 1
				}
				return -1
			}
			if ca < cb {
				return -1
			}
			return 1
		}
		i++
		j++
	}
	switch {
	case len(a)-i < len(b)-j:
		return -1
	case len(a)-i > len(b)-j:
		return 1
	}
	return strings.Compare(a, b)
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func lowerByte(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}
