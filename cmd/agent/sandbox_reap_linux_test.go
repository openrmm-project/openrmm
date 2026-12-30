package main

import "testing"

// withoutScriptCgroups runs the test as on a machine without cgroup v2.
func withoutScriptCgroups(t *testing.T) {
	t.Helper()
	previous := scriptCgroups
	scriptCgroups = &cgroupHost{root: t.TempDir()}
	t.Cleanup(func() { scriptCgroups = previous })
}

func TestStatusRunsAsReadsEveryUserID(t *testing.T) {
	const id = uint32(0x78000001)
	status := func(state, uids string) string { return "Name:\tx\nState:\t" + state + "\nUid:\t" + uids + "\n" }
	for name, tc := range map[string]struct {
		status string
		want   bool
	}{
		"all four":        {status("S (sleeping)", "2013265921\t2013265921\t2013265921\t2013265921"), true},
		"real only":       {status("R (running)", "2013265921\t0\t0\t0"), true},
		"somebody else's": {status("S (sleeping)", "1000\t1000\t1000\t1000"), false},
		"a longer number": {status("S (sleeping)", "20132659210\t0\t0\t0"), false},
		"zombie":          {status("Z (zombie)", "2013265921\t2013265921\t2013265921\t2013265921"), false},
		"no ids":          {"Name:\tx\n", false},
	} {
		if got := statusRunsAs(tc.status, id); got != tc.want {
			t.Errorf("%s = %v, want %v", name, got, tc.want)
		}
	}
}
