package models

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// How the console names a Mac, set by an administrator (devices.macos_name).
// On some networks a Mac's hostname is a name the network gives it (reported:
// imac.localdomain on a UniFi network) rather than the name set on the Mac.
// The agent reports both, and this chooses which one is the device's Hostname.
const (
	// MacOSNameHostname is the hostname the OS reports, as on every other OS.
	// The default, and the only behaviour before the option existed.
	MacOSNameHostname = "hostname"
	// MacOSNameComputerName is the Computer Name set on the Mac (System
	// Settings → General → Sharing).
	MacOSNameComputerName = "computer_name"
)

// ValidMacOSNameSource reports whether v is a known devices.macos_name value.
func ValidMacOSNameSource(v string) bool {
	return v == MacOSNameHostname || v == MacOSNameComputerName
}

// IsMacOS reports whether an agent's OS is macOS ("darwin" as the agent
// reports it; "macos" as targeting names it).
func IsMacOS(os string) bool {
	return strings.EqualFold(os, "darwin") || strings.EqualFold(os, "macos")
}

// ShownHostname is the name the console shows as a device's Hostname: the
// hostname the OS reports, or on a Mac its Computer Name when the option asks
// for it and the agent reported one. Every other OS keeps its hostname.
func ShownHostname(source, os, reportedHostname, computerName string) string {
	if source == MacOSNameComputerName && computerName != "" && IsMacOS(os) {
		return computerName
	}
	return reportedHostname
}

// maxComputerName bounds the Computer Name kept for a device. macOS keeps it
// far shorter; anything longer is not a name.
const maxComputerName = 255

// CleanComputerName is the Computer Name an agent reported, as the server
// keeps it: trimmed, without control characters, and at most maxComputerName
// characters. The device chooses this text, so it is treated as such
// wherever it is shown.
func CleanComputerName(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > maxComputerName {
		s = string([]rune(s)[:maxComputerName])
		s = strings.TrimSpace(s)
	}
	return s
}
