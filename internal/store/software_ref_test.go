package store

import (
	"strings"
	"testing"
)

// A lookup PostgreSQL cannot run, or that no inventory entry could match, is
// refused before the query: otherwise the caller's mistake fails in the
// database and is answered as a server error.
func TestSoftwareRefValidate(t *testing.T) {
	str := func(s string) *string { return &s }
	long := strings.Repeat("é", MaxSoftwareRefLen+1)
	for _, tc := range []struct {
		ref  SoftwareRef
		want string
	}{
		{SoftwareRef{Name: "Google Chrome"}, ""},
		{SoftwareRef{Name: "Google Chrome", Publisher: str("")}, ""},
		{SoftwareRef{Name: strings.Repeat("é", MaxSoftwareRefLen), Publisher: str("Google LLC")}, ""},
		{SoftwareRef{Name: "bad\x00name"}, "name contains invalid characters"},
		{SoftwareRef{Name: "bad\xffname"}, "name contains invalid characters"},
		{SoftwareRef{Name: long}, "name must be at most"},
		{SoftwareRef{Name: "Google Chrome", Publisher: str("Google\x00LLC")}, "publisher contains invalid characters"},
		{SoftwareRef{Name: "Google Chrome", Publisher: str("\xc3")}, "publisher contains invalid characters"},
		{SoftwareRef{Name: "Google Chrome", Publisher: str(long)}, "publisher must be at most"},
	} {
		err := tc.ref.Validate()
		if tc.want == "" {
			if err != nil {
				t.Errorf("Validate(%q) = %v, want nil", tc.ref.Name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Validate(%q) = %v, want an error containing %q", tc.ref.Name, err, tc.want)
		}
	}
}
