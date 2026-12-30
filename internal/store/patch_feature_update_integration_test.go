package store

import (
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/p1ngu/rmm/internal/models"
	"github.com/p1ngu/rmm/internal/protocol"
)

// reportWindows is one native Windows scan from an agent that tells feature
// updates apart.
func (f patchApprovalFixture) reportWindows(t *testing.T, agentID string, items ...protocol.PatchItem) {
	t.Helper()
	f.reportWindowsAs(t, agentID, true, items...)
}

func (f patchApprovalFixture) reportWindowsAs(t *testing.T, agentID string, classifiesUpgrades bool, items ...protocol.PatchItem) {
	t.Helper()
	requestID := uuid.NewString()
	if err := f.st.ReservePatchScan(f.ctx, agentID, requestID, false); err != nil {
		t.Fatal(err)
	}
	rep := &protocol.PatchReportMsg{OS: "windows", RequestID: requestID, ScanMode: protocol.PatchScanNative, Patches: items, ClassifiesUpgrades: classifiesUpgrades}
	if err := f.st.UpsertPatchReport(f.ctx, agentID, rep); err != nil {
		t.Fatal(err)
	}
}

// classes are the classifications of the catalog rows an update's identifier
// has, in alphabetical order.
func (f patchApprovalFixture) classes(t *testing.T, identifier string) string {
	t.Helper()
	var classes string
	if err := f.st.pool.QueryRow(f.ctx, `SELECT COALESCE(string_agg(classification, ' ' ORDER BY classification), '')
		FROM patches WHERE os='windows' AND identifier=$1`, identifier).Scan(&classes); err != nil {
		t.Fatal(err)
	}
	return classes
}

// offered are the classifications of the updates a device has with an identifier.
func (f patchApprovalFixture) offered(t *testing.T, agentID, identifier string) string {
	t.Helper()
	var classes string
	if err := f.st.pool.QueryRow(f.ctx, `SELECT COALESCE(string_agg(p.classification || ':' || ap.status, ' ' ORDER BY p.classification), '')
		FROM agent_patches ap JOIN patches p ON p.id=ap.patch_id WHERE ap.agent_id=$1 AND p.identifier=$2`, agentID, identifier).Scan(&classes); err != nil {
		t.Fatal(err)
	}
	return classes
}

func (f patchApprovalFixture) rowID(t *testing.T, identifier string, featureUpdate bool) string {
	t.Helper()
	var id string
	if err := f.st.pool.QueryRow(f.ctx, `SELECT id FROM patches WHERE identifier=$1 AND (classification='upgrade')=$2`,
		identifier, featureUpdate).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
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
	patches, featureUpdates, err := f.st.ClaimApprovedPatches(f.ctx, a1, nil)
	if err != nil || !slices.Equal(patches.Identifiers, []string{"KB5050001"}) || len(featureUpdates.Identifiers) != 0 {
		t.Fatalf("claim = %v / %v, %v; want the cumulative update only", patches, featureUpdates, err)
	}
	wantStatus(t, f, a1, "KB5050002", models.PatchStatusApproved)
	if n, err := f.st.ResetAutomaticFeatureUpdateApprovals(f.ctx); err != nil || n != 1 {
		t.Fatalf("reset = %d, %v; want 1", n, err)
	}
	wantStatus(t, f, a1, "KB5050002", models.PatchStatusMissing)

	// A person's approval, here for the site, is kept and installs it alone.
	f.decide(t, "KB5050002", "site", f.siteA, "approve")
	if n, err := f.st.ResetAutomaticFeatureUpdateApprovals(f.ctx); err != nil || n != 0 {
		t.Fatalf("reset after a recorded approval = %d, %v; want 0", n, err)
	}
	patches, featureUpdates, err = f.st.ClaimApprovedPatches(f.ctx, a1, nil)
	if err != nil || len(patches.Identifiers) != 0 || !slices.Equal(featureUpdates.Identifiers, []string{"KB5050002"}) || !featureUpdates.FeatureUpdates {
		t.Fatalf("claim = %v / %v, %v; want the feature update alone, marked", patches, featureUpdates, err)
	}
	// Only a request that has something to install is registered.
	var requests []string
	if err := f.st.pool.QueryRow(f.ctx, `SELECT array_agg(request_id ORDER BY dispatched_at) FROM agent_reboot_patch_results WHERE agent_id=$1 AND request_id<>''`, a1).Scan(&requests); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 2 || requests[1] != featureUpdates.RequestID {
		t.Fatalf("registered requests = %v; want one for each claim", requests)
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
	if _, featureUpdates, err := f.st.ClaimApprovedPatches(f.ctx, a1, nil); err != nil || len(featureUpdates.Identifiers) != 0 {
		t.Fatalf("claim = %v, %v; want nothing", featureUpdates, err)
	}
}

// Between the report that says an update is a feature update and the next
// scheduler run, a device a policy approved while it was still "other" keeps
// that status. A person's approval reaches it, so it is listed and counted.
func TestFeatureUpdateApprovalCountsAnAutomaticallyApprovedDeviceIntegration(t *testing.T) {
	f := newPatchApprovalFixture(t)
	older, current := f.agent(t, "older", f.siteA), f.agent(t, "current", f.siteA)
	item := protocol.PatchItem{Identifier: "KB5050002", Title: "Windows 11, version 25H2", Classification: protocol.PatchOther}
	f.reportWindowsAs(t, older, false, item)
	// An older agent's feature update is known by its title: no policy approves it.
	if n, err := f.st.AutoApproveForAgent(f.ctx, older, &models.PatchPolicy{AutoApprove: []string{models.PatchClassOther}}); err != nil || n != 0 {
		t.Fatalf("auto-approve = %d, %v; want 0", n, err)
	}
	// One a policy approved before the server knew that.
	if _, err := f.st.pool.Exec(f.ctx, `UPDATE agent_patches SET status='approved' WHERE agent_id=$1`, older); err != nil {
		t.Fatal(err)
	}
	item.Classification = protocol.PatchUpgrade
	f.reportWindows(t, current, item)
	wantStatus(t, f, older, item.Identifier, models.PatchStatusApproved)

	listed := func(want string) {
		t.Helper()
		rows, err := f.st.PatchDevices(f.ctx, "", f.patchID(t, item.Identifier))
		if err != nil || len(rows) != 2 {
			t.Fatalf("devices = %+v, %v; want 2", rows, err)
		}
		for _, r := range rows {
			if r.Status != want {
				t.Errorf("%s is listed as %s, want %s", r.Hostname, r.Status, want)
			}
		}
	}
	listed(models.PatchStatusMissing)
	if n := f.decide(t, item.Identifier, "site", f.siteA, "approve"); n != 2 {
		t.Fatalf("the approval changed %d devices, want 2", n)
	}
	listed(models.PatchStatusApproved)
}

// A feature update has a catalog row of its own, whichever agent reports it. An
// older agent reports it as "other": its title says what it is, or the title of
// a feature update another agent reported with the same KB does.
func TestFeatureUpdateRowsIntegration(t *testing.T) {
	f := newPatchApprovalFixture(t)
	current := f.agent(t, "current", f.siteA)
	older := f.agent(t, "older", f.siteA)
	item := func(id, title, class string) protocol.PatchItem {
		return protocol.PatchItem{Identifier: id, Title: title, KB: id, Classification: class}
	}
	want := func(what, got, want string) {
		t.Helper()
		if got != want {
			t.Fatalf("%s: %q, want %q", what, got, want)
		}
	}

	f.reportWindowsAs(t, older, false, item("KB5050001", "Feature update to Windows 11, version 25H2", protocol.PatchOther))
	want("an older agent's feature update, by its title", f.classes(t, "KB5050001"), "upgrade")

	// The title in another language is not recognised until a current agent
	// reports it too; the older device's next scan then moves it.
	localized := item("KB5050002", "Windows 11, Version 25H2 (Funktionsupdate) de", protocol.PatchOther)
	localized.Title = "Funktionsupdate fuer Windows 11"
	f.reportWindowsAs(t, older, false, localized)
	want("an unknown title", f.classes(t, "KB5050002"), "other")
	localized.Classification = protocol.PatchUpgrade
	f.reportWindows(t, current, localized)
	want("a current agent's report", f.classes(t, "KB5050002"), "other upgrade")
	localized.Classification = protocol.PatchOther
	f.reportWindowsAs(t, older, false, localized)
	want("the older device after its next scan", f.offered(t, older, "KB5050002"), "upgrade:missing")

	// A monthly update that names a version is not a feature update.
	f.reportWindowsAs(t, older, false, item("KB5050003", "2026-12 Cumulative Update for Windows 11, version 26H2 for x64-based Systems", protocol.PatchOther))
	want("a monthly update", f.classes(t, "KB5050003"), "other")

	// Only Windows has feature updates.
	if err := f.st.UpsertPatchReport(f.ctx, older, &protocol.PatchReportMsg{OS: "linux", Patches: []protocol.PatchItem{item("openssl", "openssl", protocol.PatchUpgrade)}}); err != nil {
		t.Fatal(err)
	}
	var class string
	if err := f.st.pool.QueryRow(f.ctx, `SELECT classification FROM patches WHERE os='linux' AND identifier='openssl'`).Scan(&class); err != nil || class != models.PatchClassOther {
		t.Fatalf("a Linux package reported as a feature update: %q, %v; want other", class, err)
	}

	// An agent that tells them apart and still says "other" is right, and the
	// device no longer has the wrong one.
	f.reportWindows(t, current, item("KB2267602", "Security Intelligence Update", protocol.PatchUpgrade))
	f.reportWindows(t, current, item("KB2267602", "Security Intelligence Update", protocol.PatchOther))
	want("a wrong upgrade report", f.offered(t, current, "KB2267602"), "other:missing")
}

// KB5143579 was both the December 2026 security update and Windows 11, version
// 26H2. A decision on one is not a decision on the other, and each is installed
// in a request of its own.
func TestFeatureUpdateSharingAKBIntegration(t *testing.T) {
	f := newPatchApprovalFixture(t)
	a1, a2 := f.agent(t, "w1", f.siteA), f.agent(t, "w2", f.siteA)
	security := protocol.PatchItem{Identifier: "KB5143579", KB: "KB5143579", Title: "2026-12 Security Update (KB5143579)", Classification: protocol.PatchSecurity}
	feature := protocol.PatchItem{Identifier: "KB5143579", KB: "KB5143579", Title: "Windows 11, version 26H2", Classification: protocol.PatchUpgrade}
	f.reportWindows(t, a1, feature, security)
	olderFeature := feature
	olderFeature.Classification = protocol.PatchOther
	f.reportWindowsAs(t, a2, false, security, olderFeature)
	for _, a := range []string{a1, a2} {
		if got := f.offered(t, a, "KB5143579"); got != "security:missing upgrade:missing" {
			t.Fatalf("offered = %q", got)
		}
	}

	// A policy approves the security update only, and only that is sent.
	if n, err := f.st.AutoApproveForAgent(f.ctx, a1, &models.PatchPolicy{AutoApprove: []string{models.PatchClassSecurity}}); err != nil || n != 1 {
		t.Fatalf("auto-approve = %d, %v; want 1", n, err)
	}
	patches, featureUpdates, err := f.st.ClaimApprovedPatches(f.ctx, a1, nil)
	if err != nil || !slices.Equal(patches.Identifiers, []string{"KB5143579"}) || len(featureUpdates.Identifiers) != 0 {
		t.Fatalf("claim = %v / %v, %v; want the security update alone", patches, featureUpdates, err)
	}

	// Declining the feature update leaves the security update as it is.
	if _, err := f.st.SetApproval(f.ctx, f.rowID(t, "KB5143579", true), "", "", "decline", "manual", "tester"); err != nil {
		t.Fatal(err)
	}
	if got := f.offered(t, a1, "KB5143579"); got != "security:installing upgrade:excluded" {
		t.Fatalf("after declining the feature update: %q", got)
	}
	// The result is the security update's, not the feature update's.
	if err := f.st.ApplyPatchResult(f.ctx, a1, &protocol.PatchResultMsg{RequestID: patches.RequestID,
		Results: []protocol.PatchResultItem{{Identifier: "KB5143579", Success: true}}}); err != nil {
		t.Fatal(err)
	}
	if got := f.offered(t, a1, "KB5143579"); got != "security:installed upgrade:excluded" {
		t.Fatalf("after the result: %q", got)
	}

	// Approving both sends two requests, each with its own result.
	for _, featureUpdate := range []bool{false, true} {
		if _, err := f.st.SetApproval(f.ctx, f.rowID(t, "KB5143579", featureUpdate), "agent", a2, "approve", "manual", "tester"); err != nil {
			t.Fatal(err)
		}
	}
	patches, featureUpdates, err = f.st.ClaimApprovedPatches(f.ctx, a2, nil)
	if err != nil || len(patches.Identifiers) != 1 || len(featureUpdates.Identifiers) != 1 || patches.RequestID == featureUpdates.RequestID {
		t.Fatalf("claim = %v / %v, %v; want one in each request", patches, featureUpdates, err)
	}
	if err := f.st.ApplyPatchResult(f.ctx, a2, &protocol.PatchResultMsg{RequestID: featureUpdates.RequestID,
		Results: []protocol.PatchResultItem{{Identifier: "KB5143579", Error: "0x80070643"}}}); err != nil {
		t.Fatal(err)
	}
	if got := f.offered(t, a2, "KB5143579"); got != "security:installing upgrade:failed" {
		t.Fatalf("after the feature update failed: %q", got)
	}
}

// An automatic restart waits for the install that is running: the agent would
// hold it for hours and restart outside the maintenance window.
func TestAutomaticRebootWaitsForARunningInstallIntegration(t *testing.T) {
	f := newPatchApprovalFixture(t)
	a1 := f.agent(t, "w1", f.siteA)
	f.reportWindows(t, a1, protocol.PatchItem{Identifier: "KB5050002", Title: "Windows 11, version 25H2", Classification: protocol.PatchUpgrade})
	f.decide(t, "KB5050002", "agent", a1, "approve")
	if err := f.st.ObserveReboot(f.ctx, a1, &protocol.RebootStatus{Status: "required", BootID: "boot-one"}); err != nil {
		t.Fatal(err)
	}
	eligible := func() bool {
		t.Helper()
		ids, err := f.st.RebootEligibleAgents(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		return slices.Contains(ids, a1)
	}
	if !eligible() {
		t.Fatal("a pending restart with no install running is not eligible")
	}
	claim := func() string {
		t.Helper()
		if _, err := f.st.pool.Exec(f.ctx, `UPDATE agent_patches SET status='approved' WHERE agent_id=$1`, a1); err != nil {
			t.Fatal(err)
		}
		_, featureUpdates, err := f.st.ClaimApprovedPatches(f.ctx, a1, nil)
		if err != nil || len(featureUpdates.Identifiers) != 1 {
			t.Fatalf("claim = %v, %v", featureUpdates, err)
		}
		return featureUpdates.RequestID
	}
	first := claim()
	if eligible() {
		t.Fatal("eligible while an install is running")
	}
	if _, err := f.st.ClaimAutomaticRebootRequest(f.ctx, a1); !errors.Is(err, ErrConflict) {
		t.Fatalf("automatic restart claimed during an install: %v", err)
	}
	// The result ends the install, even one that leaves an update out.
	if err := f.st.ApplyPatchResult(f.ctx, a1, &protocol.PatchResultMsg{RequestID: first}); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, f, a1, "KB5050002", models.PatchStatusInstalling)
	if !eligible() {
		t.Fatal("not eligible after the result arrived")
	}
	// So does the result of an older agent, which does not return the ID.
	claim()
	if eligible() {
		t.Fatal("eligible while a second install is running")
	}
	if err := f.st.ApplyPatchResult(f.ctx, a1, &protocol.PatchResultMsg{Results: []protocol.PatchResultItem{{Identifier: "KB5050002", Error: "failed"}}}); err != nil {
		t.Fatal(err)
	}
	if !eligible() {
		t.Fatal("not eligible after a result without a request ID")
	}
	// An agent that never answered does not hold the restart for good.
	claim()
	if _, err := f.st.pool.Exec(f.ctx, `UPDATE agent_reboot_patch_results SET dispatched_at=now()-interval '8 hours' WHERE agent_id=$1`, a1); err != nil {
		t.Fatal(err)
	}
	if !eligible() {
		t.Fatal("an old request still holds the restart")
	}
	if _, err := f.st.ClaimAutomaticRebootRequest(f.ctx, a1); err != nil {
		t.Fatalf("claim after an old install: %v", err)
	}
}

// Naming a KB means the ordinary update while the
// device needs it; a catalog id names one exactly.
func TestNamingAKBDoesNotStartItsFeatureUpdateIntegration(t *testing.T) {
	f := newPatchApprovalFixture(t)
	a1 := f.agent(t, "w1", f.siteA)
	f.reportWindows(t, a1,
		protocol.PatchItem{Identifier: "KB5143579", KB: "KB5143579", Title: "2026-12 Security Update", Classification: protocol.PatchSecurity},
		protocol.PatchItem{Identifier: "KB5143579", KB: "KB5143579", Title: "Windows 11, version 26H2", Classification: protocol.PatchUpgrade})
	feature := f.rowID(t, "KB5143579", true)
	for _, id := range []string{f.rowID(t, "KB5143579", false), feature} {
		if _, err := f.st.SetApproval(f.ctx, id, "", "", "approve", "manual", "tester"); err != nil {
			t.Fatal(err)
		}
	}
	patches, featureUpdates, err := f.st.ClaimApprovedPatches(f.ctx, a1, []string{"KB5143579"})
	if err != nil || len(patches.Identifiers) != 1 || len(featureUpdates.Identifiers) != 0 {
		t.Fatalf("claim by KB = %v / %v, %v; want the security update alone", patches, featureUpdates, err)
	}
	// Not even with the security update on its way.
	if patches, featureUpdates, err = f.st.ClaimApprovedPatches(f.ctx, a1, []string{"KB5143579"}); err != nil || len(patches.Identifiers)+len(featureUpdates.Identifiers) != 0 {
		t.Fatalf("second claim by KB = %v / %v, %v; want nothing", patches, featureUpdates, err)
	}
	patches, featureUpdates, err = f.st.ClaimApprovedPatches(f.ctx, a1, []string{feature})
	if err != nil || len(patches.Identifiers) != 0 || !slices.Equal(featureUpdates.Identifiers, []string{"KB5143579"}) {
		t.Fatalf("claim by id = %v / %v, %v; want the feature update, by its KB", patches, featureUpdates, err)
	}
}
