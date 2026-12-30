package protocol

import (
	"regexp"
	"strings"
)

const (
	// MaxPatchCVEs bounds the CVE ids one patch may carry. Cumulative Windows
	// updates list a few hundred; anything beyond this is not a real advisory.
	MaxPatchCVEs = 500
	minCVELen    = len("CVE-0000-0000")
	maxCVELen    = len("CVE-0000-0000000")
)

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
	var seen map[string]bool
	var out []string
	for _, c := range in {
		c = strings.TrimSpace(c)
		if len(c) < minCVELen || len(c) > maxCVELen {
			continue
		}
		c = strings.ToUpper(c)
		if !IsCVE(c) || seen[c] {
			continue
		}
		if seen == nil {
			seen = make(map[string]bool, min(len(in), MaxPatchCVEs))
		}
		seen[c] = true
		out = append(out, c)
		if len(out) == MaxPatchCVEs {
			break
		}
	}
	return out
}
