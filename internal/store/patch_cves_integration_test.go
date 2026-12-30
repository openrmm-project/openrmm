package store

import (
	"reflect"
	"testing"

	"github.com/google/uuid"
	"github.com/p1ngu/rmm/internal/protocol"
)

// The catalog row for a patch is shared by every device missing it. Agents
// without CVE collection (0.14.0 and older) report it without CVEs; that must
// not wipe the CVEs a newer agent reported, or they would come and go with
// every scan. A full scan (native or refreshed) replaces the catalog fields
// since 0.14.0, so the case that matters is a full scan with no CVEs.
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
	// mode "" sends what an agent from before scan requests sends: no request
	// ID, which the server records as a legacy scan.
	report := func(agentID, mode string, cves ...string) {
		t.Helper()
		rep := &protocol.PatchReportMsg{OS: "linux", ScanMode: mode, Patches: []protocol.PatchItem{
			{Identifier: "openssl-3.0.7", Title: "openssl", Classification: protocol.PatchSecurity, CVEs: cves},
		}}
		if mode != "" {
			rep.RequestID = uuid.NewString()
			if err := f.st.ReservePatchScan(f.ctx, agentID, rep.RequestID, false); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.st.UpsertPatchReport(f.ctx, agentID, rep); err != nil {
			t.Fatal(err)
		}
	}

	report(newer, protocol.PatchScanNative, "CVE-2026-1111", "cve-2026-1112", "<script>", "CVE-2026-1111")
	want := []string{"CVE-2026-1111", "CVE-2026-1112"}
	if got := cves(); !reflect.DeepEqual(got, want) {
		t.Fatalf("after the newer agent: cves = %v, want %v (normalized)", got, want)
	}
	report(older, protocol.PatchScanNative)
	if got := cves(); !reflect.DeepEqual(got, want) {
		t.Fatalf("a full scan without CVE collection wiped the CVEs: %v", got)
	}
	report(older, "")
	if got := cves(); !reflect.DeepEqual(got, want) {
		t.Fatalf("a legacy report wiped the CVEs: %v", got)
	}
	report(newer, protocol.PatchScanCached, "CVE-2026-2222")
	if got := cves(); !reflect.DeepEqual(got, want) {
		t.Fatalf("a cached scan must not replace known CVEs: %v", got)
	}
	report(newer, protocol.PatchScanNative, "CVE-2026-3333")
	if got := cves(); !reflect.DeepEqual(got, []string{"CVE-2026-3333"}) {
		t.Fatalf("a newer full scan's list must replace the old one: %v", got)
	}
}
