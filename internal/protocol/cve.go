package protocol

import (
	"regexp"
	"strings"
)

// MaxPatchCVEs bounds the CVE ids one patch may carry. Cumulative Windows
// updates list a few hundred; anything beyond this is not a real advisory.
const MaxPatchCVEs = 500

var cvePattern = regexp.MustCompile(`^CVE-[0-9]{4}-[0-9]{4,7}$`)

// IsCVE reports whether s is a well-formed CVE id (upper case).
func IsCVE(s string) bool { return cvePattern.MatchString(s) }

// NormalizeCVEs upper-cases and trims CVE ids, drops anything that is not one,
// removes duplicates (keeping first-seen order) and caps the list at
// MaxPatchCVEs. The agent and the server both apply it, so a malformed or
// hostile report cannot put arbitrary text in the patch catalog.
func NormalizeCVEs(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	var out []string
	for _, c := range in {
		c = strings.ToUpper(strings.TrimSpace(c))
		if !IsCVE(c) || seen[c] {
			continue
		}
		seen[c] = true
		out = append(out, c)
		if len(out) == MaxPatchCVEs {
			break
		}
	}
	return out
}
