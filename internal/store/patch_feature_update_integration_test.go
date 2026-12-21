package store

import (
	"testing"

	"github.com/google/uuid"

	"github.com/p1ngu/rmm/internal/models"
	"github.com/p1ngu/rmm/internal/protocol"
)

// reportWindows is one native Windows scan from an agent.
func (f patchApprovalFixture) reportWindows(t *testing.T, agentID string, items ...protocol.PatchItem) {
	t.Helper()
	requestID := uuid.NewString()
	if err := f.st.ReservePatchScan(f.ctx, agentID, requestID, false); err != nil {
		t.Fatal(err)
	}
	rep := &protocol.PatchReportMsg{OS: "windows", RequestID: requestID, ScanMode: protocol.PatchScanNative, Patches: items}
	if err := f.st.UpsertPatchReport(f.ctx, agentID, rep); err != nil {
		t.Fatal(err)
	}
}

func (f patchApprovalFixture) classification(t *testing.T, identifier string) string {
	t.Helper()
	var class string
	if err := f.st.pool.QueryRow(f.ctx, `SELECT classification FROM patches WHERE os='windows' AND identifier=$1`, identifier).Scan(&class); err != nil {
		t.Fatal(err)
	}
	return class
}

// A Windows feature update installs only once a person approves it: a policy
// never approves it, an approval it already gave is withdrawn, and the claim
// sends it in a set of its own.
func TestFeatureUpdatesInstallOnlyWithARecordedApprovalIntegration(t *testing.T) {
	f := newPatchApprovalFixture(t)
	a1 := f.agent(t, "w1", f.siteA)
	f.reportWindows(t, a1,
		protocol.PatchItem{Identifier: "KB5050001", Title: "Cumulative update", Classification: protocol.PatchOther},
		protocol.PatchItem{Identifier: "KB5050002", Title: "Windows 11, version 25H2", Classification: protocol.PatchUpgrade})

	// Even a policy saved with "upgrade" before validation refused it.
	n, err := f.st.AutoApproveForAgent(f.ctx, a1, &models.PatchPolicy{AutoApprove: []string{models.PatchClassOther, models.PatchClassUpgrade}})
	if err != nil || n != 1 {
		t.Fatalf("auto-approve = %d, %v; want only the cumulative update", n, err)
	}
	wantStatus(t, f, a1, "KB5050001", models.PatchStatusApproved)
	wantStatus(t, f, a1, "KB5050002", models.PatchStatusMissing)

	// A feature update a policy approved while it was still "other".
	if _, err := f.st.pool.Exec(f.ctx, `UPDATE agent_patches SET status='approved' WHERE agent_id=$1 AND patch_id=$2`,
		a1, f.patchID(t, "KB5050002")); err != nil {
		t.Fatal(err)
	}
	ids, err := f.st.ApprovedIdentifiers(f.ctx, a1)
	if err != nil || len(ids) != 1 || ids[0] != "KB5050001" {
		t.Fatalf("approved identifiers = %v, %v; want only KB5050001", ids, err)
	}
	patches, featureUpdates, err := f.st.ClaimApprovedPatchSets(f.ctx, a1, nil)
	if err != nil || len(patches) != 1 || patches[0] != "KB5050001" || len(featureUpdates) != 0 {
		t.Fatalf("claim = %v / %v, %v; want the cumulative update only", patches, featureUpdates, err)
	}
	wantStatus(t, f, a1, "KB5050002", models.PatchStatusApproved)
	if n, err := f.st.ResetAutomaticFeatureUpdateApprovals(f.ctx, a1); err != nil || n != 1 {
		t.Fatalf("reset = %d, %v; want 1", n, err)
	}
	wantStatus(t, f, a1, "KB5050002", models.PatchStatusMissing)

	// A person's approval, here for the site, is kept and installs it alone.
	f.decide(t, "KB5050002", "site", f.siteA, "approve")
	if n, err := f.st.ResetAutomaticFeatureUpdateApprovals(f.ctx, a1); err != nil || n != 0 {
		t.Fatalf("reset after a recorded approval = %d, %v; want 0", n, err)
	}
	patches, featureUpdates, err = f.st.ClaimApprovedPatchSets(f.ctx, a1, nil)
	if err != nil || len(patches) != 0 || len(featureUpdates) != 1 || featureUpdates[0] != "KB5050002" {
		t.Fatalf("claim = %v / %v, %v; want the feature update alone", patches, featureUpdates, err)
	}
	wantStatus(t, f, a1, "KB5050002", models.PatchStatusInstalling)
}

// A decline closer to the device wins over a wider approval, as everywhere.
func TestFeatureUpdateDeclinedForTheDeviceIsNotClaimedIntegration(t *testing.T) {
	f := newPatchApprovalFixture(t)
	a1 := f.agent(t, "w1", f.siteA)
	f.reportWindows(t, a1, protocol.PatchItem{Identifier: "KB5050002", Title: "Windows 11, version 25H2", Classification: protocol.PatchUpgrade})
	f.decide(t, "KB5050002", "", "", "approve")
	f.decide(t, "KB5050002", "agent", a1, "decline")
	// Force the row back to approved: only the recorded decisions may count.
	if _, err := f.st.pool.Exec(f.ctx, `UPDATE agent_patches SET status='approved' WHERE agent_id=$1`, a1); err != nil {
		t.Fatal(err)
	}
	if _, featureUpdates, err := f.st.ClaimApprovedPatchSets(f.ctx, a1, nil); err != nil || len(featureUpdates) != 0 {
		t.Fatalf("claim = %v, %v; want nothing", featureUpdates, err)
	}
}

// Once an agent reports an update as a feature update, an older agent that
// reports it as "other" does not change the catalog back. Only "other" is held
// off: a report with a severity or the security category still replaces it, so
// one agent cannot keep a security update out of every policy for good.
func TestFeatureUpdateClassificationSticksIntegration(t *testing.T) {
	f := newPatchApprovalFixture(t)
	current := f.agent(t, "current", f.siteA)
	older := f.agent(t, "older", f.siteA)

	f.reportWindows(t, current, protocol.PatchItem{Identifier: "KB5050002", Title: "Windows 11, version 25H2", Classification: protocol.PatchUpgrade})
	f.reportWindows(t, older, protocol.PatchItem{Identifier: "KB5050002", Title: "Windows 11, version 25H2", Classification: protocol.PatchOther})
	if got := f.classification(t, "KB5050002"); got != models.PatchClassUpgrade {
		t.Fatalf("after an older agent's report: %q, want upgrade", got)
	}

	f.reportWindows(t, older, protocol.PatchItem{Identifier: "KB5050003", Title: "Windows 11, version 26H1", Classification: protocol.PatchOther})
	f.reportWindows(t, current, protocol.PatchItem{Identifier: "KB5050003", Title: "Windows 11, version 26H1", Classification: protocol.PatchUpgrade})
	if got := f.classification(t, "KB5050003"); got != models.PatchClassUpgrade {
		t.Fatalf("a row an older agent created: %q, want upgrade", got)
	}

	f.reportWindows(t, current, protocol.PatchItem{Identifier: "KB5050004", Title: "Cumulative update", Classification: protocol.PatchUpgrade})
	f.reportWindows(t, older, protocol.PatchItem{Identifier: "KB5050004", Title: "Cumulative update", Classification: protocol.PatchSecurity})
	if got := f.classification(t, "KB5050004"); got != models.PatchClassSecurity {
		t.Fatalf("a security report after an upgrade one: %q, want security", got)
	}
}
