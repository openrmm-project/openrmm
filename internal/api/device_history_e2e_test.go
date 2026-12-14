package api

import (
	"context"
	"encoding/json"
	"net/url"
	"testing"

	"github.com/google/uuid"
	"github.com/p1ngu/rmm/internal/models"
	"github.com/p1ngu/rmm/internal/protocol"
	"github.com/p1ngu/rmm/internal/store"
)

type historyPage struct {
	Items      []store.DeviceHistoryItem `json:"items"`
	HasMore    bool                      `json:"has_more"`
	NextCursor string                    `json:"next_cursor"`
	Categories []string                  `json:"categories"`
}

func (f *scriptFixture) history(t *testing.T, agentID, query string) historyPage {
	t.Helper()
	rec := f.do("GET", "/api/devices/"+agentID+"/history"+query, "")
	if rec.Code != 200 {
		t.Fatalf("history%s = %d %s", query, rec.Code, rec.Body.String())
	}
	var p historyPage
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func historyKinds(p historyPage) map[string]int {
	out := map[string]int{}
	for _, it := range p.Items {
		out[it.Kind]++
	}
	return out
}

// Runs in the PostgreSQL CI job. A device's History tab shows what it has
// done, from each record that keeps it: OS patch results (which agent_patches
// overwrites), restarts, agent updates and connection changes recorded by the
// agents trigger, jobs, alerts and the audit entries about the device.
func TestDeviceHistoryE2EIntegration(t *testing.T) {
	f := newScriptFixture(t)
	ctx := context.Background()
	c, err := f.store.CreateClient(ctx, "History-"+uuid.NewString()[:8])
	if err != nil {
		t.Fatal(err)
	}
	site, err := f.store.CreateSite(ctx, c.ID, "HQ")
	if err != nil {
		t.Fatal(err)
	}
	a, err := f.store.CreateAgent(ctx, "HIST-"+uuid.NewString()[:8], "windows", "amd64", "0.13.2", "tok-"+uuid.NewString(), &site.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.store.CreateAgent(ctx, "OTHER-"+uuid.NewString()[:8], "windows", "amd64", "0.13.2", "tok-"+uuid.NewString(), &site.ID, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Connection, agent version and restart: from the agents row. A new
	// agent row starts online.
	if err := f.store.MarkAgentOffline(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.store.SetAgentStatus(ctx, a.ID, models.AgentOnline); err != nil {
		t.Fatal(err)
	}
	if err := f.store.TouchAgent(ctx, a.ID); err != nil { // already online: no new event
		t.Fatal(err)
	}
	if err := f.store.RefreshAgentInfo(ctx, a.ID, store.AgentNames{Shown: a.Hostname, Reported: a.Hostname}, "windows", "amd64", "0.14.0"); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertInventory(ctx, a.ID, []byte(`{"hostname":"h","uptime_sec":7200}`)); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertInventory(ctx, a.ID, []byte(`{"hostname":"h","uptime_sec":60}`)); err != nil {
		t.Fatal(err)
	}

	// OS patches: two results for patches the device has, one for a patch it
	// does not, which is not recorded.
	if err := f.store.UpsertPatchReport(ctx, a.ID, &protocol.PatchReportMsg{OS: "windows", Patches: []protocol.PatchItem{
		{Identifier: "KB5001", Title: "2026-12 Cumulative Update", Classification: "security", KB: "KB5001"},
		{Identifier: "KB5002", Title: "", Classification: "critical", KB: "KB5002"},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.ApplyPatchResult(ctx, a.ID, &protocol.PatchResultMsg{Results: []protocol.PatchResultItem{
		{Identifier: "KB5001", Success: true, RebootRequired: true},
		{Identifier: "KB5002", Success: false, Error: "0x80240022 download failed"},
		{Identifier: "KB-NOT-MINE", Success: false, Error: "forged"},
	}}); err != nil {
		t.Fatal(err)
	}

	// A failed script, an alert, and an audit entry about the device.
	job, err := f.store.CreateJob(ctx, &models.Job{AgentID: a.ID, Type: models.JobRunScript, Description: "Clear temp", Shell: "powershell", Script: "x", Status: models.JobPending, CreatedBy: "tester"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.SetJobResult(ctx, job.ID, models.JobFailed, 1, "", "Access is denied."); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.RaiseAlert(ctx, &a.ID, "agent", nil, "warning", "Disk C: is 95% full"); err != nil {
		t.Fatal(err)
	}
	if err := f.store.AddAudit(ctx, "alice", "device.move", a.ID, []byte(`{"site":"HQ"}`)); err != nil {
		t.Fatal(err)
	}
	if err := f.store.AddAudit(ctx, "alice", "script.update", a.ID, nil); err != nil { // not a device action
		t.Fatal(err)
	}
	// Another device's history stays its own.
	if err := f.store.SetAgentStatus(ctx, other.ID, models.AgentOnline); err != nil {
		t.Fatal(err)
	}

	p := f.history(t, a.ID, "")
	got := historyKinds(p)
	want := map[string]int{"patch_installed": 1, "patch_failed": 1, "restarted": 1, "agent_updated": 1, "job": 1, "alert_opened": 1, "device.move": 1}
	for k, n := range want {
		if got[k] != n {
			t.Errorf("default history: %d × %s, want %d (all: %v)", got[k], k, n, got)
		}
	}
	for _, k := range []string{"online", "offline", "script.update"} {
		if got[k] != 0 {
			t.Errorf("default history includes %s: %v", k, got)
		}
	}
	for _, it := range p.Items {
		switch it.Kind {
		case "patch_failed":
			if it.Outcome != "failed" || it.Title != "KB5002" || it.Detail["error"] != "0x80240022 download failed" {
				t.Errorf("patch_failed entry = %+v", it)
			}
		case "patch_installed":
			if it.Outcome != "ok" || it.Title != "2026-12 Cumulative Update" || it.Detail["reboot_required"] != true {
				t.Errorf("patch_installed entry = %+v", it)
			}
		case "agent_updated":
			if it.Detail["from"] != "0.13.2" || it.Detail["to"] != "0.14.0" {
				t.Errorf("agent_updated entry = %+v", it)
			}
		case "job":
			if it.Outcome != "failed" || it.Category != "scripts" || it.Detail["output_tail"] != "Access is denied." {
				t.Errorf("job entry = %+v", it)
			}
		}
	}

	conn := historyKinds(f.history(t, a.ID, "?categories=connection"))
	if conn["online"] != 1 || conn["offline"] != 1 || len(conn) != 2 {
		t.Errorf("connection history = %v, want one offline and one online", conn)
	}

	problems := historyKinds(f.history(t, a.ID, "?problems=1"))
	if len(problems) != 3 || problems["patch_failed"] != 1 || problems["job"] != 1 || problems["alert_opened"] != 1 {
		t.Errorf("problems only = %v, want the failed patch, the failed job and the alert", problems)
	}

	// Paging: two at a time, no entry twice, none lost.
	seen := map[string]bool{}
	query := "?limit=2"
	for pages := 0; ; pages++ {
		if pages > 10 {
			t.Fatal("paging did not end")
		}
		page := f.history(t, a.ID, query)
		for _, it := range page.Items {
			if seen[it.ID] {
				t.Fatalf("entry %s on two pages", it.ID)
			}
			seen[it.ID] = true
		}
		if !page.HasMore {
			break
		}
		query = "?limit=2&cursor=" + url.QueryEscape(page.NextCursor)
	}
	if len(seen) != len(p.Items) {
		t.Errorf("paging found %d entries, one page of 50 found %d", len(seen), len(p.Items))
	}

	// Someone who may see the device but not its patches, jobs or alerts
	// gets the rest of its history, and is told which categories they have.
	restore := f.asUser(t, "", []string{models.PermDevicesView}, nil)
	limited := f.history(t, a.ID, "?categories=updates,scripts,alerts,device")
	restore()
	lk := historyKinds(limited)
	if lk["patch_failed"] != 0 || lk["job"] != 0 || lk["alert_opened"] != 0 || lk["restarted"] != 1 || lk["device.move"] != 1 {
		t.Errorf("devices.view only = %v", lk)
	}
	if len(limited.Categories) != 3 {
		t.Errorf("devices.view only may read %v, want remote, device and connection", limited.Categories)
	}

	if rec := f.do("GET", "/api/devices/"+a.ID+"/history?cursor=yesterday", ""); rec.Code != 400 {
		t.Errorf("a bad cursor = %d, want 400", rec.Code)
	}
}
