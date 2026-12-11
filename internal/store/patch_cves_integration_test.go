package store

import (
	"reflect"
	"testing"

	"github.com/p1ngu/rmm/internal/protocol"
)

// The catalog row for a patch is shared by every device missing it. A device
// on an older agent reports it without CVEs; that must not wipe the CVEs a
// newer agent reported, or they would come and go with every scan.
func TestPatchCVEsSurviveAnOlderAgentsReport(t *testing.T) {
	f := newPatchApprovalFixture(t)
	newer := f.agent(t, "newer", f.siteA)
	older := f.agent(t, "older", f.siteB)
	cves := func() []string {
		t.Helper()
		var got []string
		if err := f.st.pool.QueryRow(f.ctx, `SELECT cves FROM patches WHERE os='linux' AND identifier='openssl-3.0.7'`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	report := func(agentID string, cves ...string) {
		t.Helper()
		rep := &protocol.PatchReportMsg{OS: "linux", Patches: []protocol.PatchItem{
			{Identifier: "openssl-3.0.7", Title: "openssl", Classification: protocol.PatchSecurity, CVEs: cves},
		}}
		if err := f.st.UpsertPatchReport(f.ctx, agentID, rep); err != nil {
			t.Fatal(err)
		}
	}

	report(newer, "CVE-2026-1111", "cve-2026-1112", "<script>", "CVE-2026-1111")
	want := []string{"CVE-2026-1111", "CVE-2026-1112"}
	if got := cves(); !reflect.DeepEqual(got, want) {
		t.Fatalf("after the newer agent: cves = %v, want %v (normalized)", got, want)
	}
	report(older)
	if got := cves(); !reflect.DeepEqual(got, want) {
		t.Fatalf("an older agent's empty list wiped the CVEs: %v", got)
	}
	report(newer, "CVE-2026-3333")
	if got := cves(); !reflect.DeepEqual(got, []string{"CVE-2026-3333"}) {
		t.Fatalf("a newer list must replace the old one: %v", got)
	}
}
