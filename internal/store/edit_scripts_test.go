package store

import (
	"testing"

	"github.com/p1ngu/rmm/internal/models"
)

// An edit proposal may choose another script, but never one that gives the runs
// more rights than they have now.
func TestEditScriptsRaisesModeOnlyOnASwapToMoreRights(t *testing.T) {
	const low, full = models.ExecSandboxed, models.ExecElevated
	for _, tc := range []struct {
		name string
		e    EditScripts
		want bool
	}{
		{"sandboxed to elevated", EditScripts{"a", "b", low, full}, true},
		{"elevated to elevated", EditScripts{"a", "b", full, full}, false},
		{"elevated to sandboxed", EditScripts{"a", "b", full, low}, false},
		{"sandboxed to sandboxed", EditScripts{"a", "b", low, low}, false},
		{"the same script", EditScripts{"a", "a", low, full}, false},
		{"from no script at all", EditScripts{"", "b", low, full}, true},
	} {
		if got := tc.e.RaisesMode(); got != tc.want {
			t.Errorf("%s: RaisesMode = %v, want %v", tc.name, got, tc.want)
		}
	}
}
