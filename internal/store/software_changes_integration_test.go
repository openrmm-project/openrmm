package store

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestSoftwareChangeLogIntegration(t *testing.T) {
	f := newPatchApprovalFixture(t)
	agent := f.agent(t, "pc-1", f.siteA)
	other := f.agent(t, "pc-2", f.siteB)
	item := func(name, version, scope string) map[string]any {
		return map[string]any{"name": name, "version": version, "manufacturer": "Vendor", "scope": scope}
	}
	// snapshot sends an inventory the way a current agent does; extra sets or
	// removes the completeness fields.
	snapshot := func(id string, extra map[string]any, items ...map[string]any) {
		t.Helper()
		if items == nil {
			items = []map[string]any{} // nothing installed, not a failed collection
		}
		inv := map[string]any{"hostname": "pc", "software": items, "software_total": len(items), "software_truncated": false}
		for k, v := range extra {
			if v == nil {
				delete(inv, k)
			} else {
				inv[k] = v
			}
		}
		raw, err := json.Marshal(inv)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.st.UpsertInventory(f.ctx, id, raw); err != nil {
			t.Fatal(err)
		}
	}
	// changes returns the device's change rows not yet seen, as sorted
	// "change name version scope" strings.
	seen := 0
	changes := func() []string {
		t.Helper()
		all, err := f.st.SoftwareChanges(f.ctx, agent, 0)
		if err != nil {
			t.Fatal(err)
		}
		fresh := all[:len(all)-seen]
		seen = len(all)
		var out []string
		for _, c := range fresh {
			out = append(out, strings.TrimSpace(c.Change+" "+c.Name+" "+c.Version+" "+c.Scope))
		}
		sort.Strings(out)
		return out
	}
	expect := func(step string, want ...string) {
		t.Helper()
		got := changes()
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Fatalf("%s: changes = %q, want %q", step, got, want)
		}
	}
	// setAside is whether the device's last complete list is stored beside its
	// snapshot. It must be only while the snapshot itself has an incomplete one.
	setAside := func(step string, want bool) {
		t.Helper()
		var got bool
		if err := f.st.pool.QueryRow(f.ctx, `SELECT software_last_complete IS NOT NULL FROM inventory WHERE agent_id=$1`, agent).Scan(&got); err != nil || got != want {
			t.Fatalf("%s: list stored apart = %v, want %v (%v)", step, got, want, err)
		}
	}
	chrome120, chrome121 := item("Chrome", "120", "machine"), item("Chrome", "121", "machine")
	zip := item("7-Zip", "23.01", "machine")
	zoom := item("Zoom", "6.2", "user:S-1-5-21-1-2-3-1001")
	vlc := item("VLC", "3.0.21", "machine")

	snapshot(agent, map[string]any{"software_total": nil, "software_truncated": nil}, chrome120)
	expect("an agent too old to report software_total")
	snapshot(agent, nil, chrome120, zip)
	expect("the first complete list is a starting point, not an install")

	snapshot(agent, nil, chrome121, zip, zoom)
	expect("upgrade and per-user install",
		"added Chrome 121 machine", "added Zoom 6.2 user:S-1-5-21-1-2-3-1001", "removed Chrome 120 machine")
	setAside("complete snapshots", false)

	raw := []byte(`{"hostname":"pc","software":null}`)
	if err := f.st.UpsertInventory(f.ctx, agent, raw); err != nil {
		t.Fatal(err)
	}
	expect("failed collection")
	setAside("failed collection", true)
	snapshot(agent, map[string]any{"software_partial": true}, zip)
	expect("a partial list must not read as removals")
	snapshot(agent, map[string]any{"software_total": 4000, "software_truncated": true}, zip)
	expect("a truncated list must not read as removals")

	// VLC appeared while the lists were incomplete: the next complete list is
	// compared with the last complete one, so it is not lost.
	snapshot(agent, nil, chrome121, zip, zoom, vlc)
	expect("change made during incomplete snapshots", "added VLC 3.0.21 machine")
	setAside("complete again", false)

	// Two copies of one version are two entries; one going away is a change.
	reader := item("Reader", "19.0", "machine")
	snapshot(agent, nil, chrome121, zip, zoom, vlc, reader, reader)
	expect("two copies", "added Reader 19.0 machine", "added Reader 19.0 machine")
	snapshot(agent, nil, chrome121, zip, zoom, vlc, reader)
	expect("one copy removed", "removed Reader 19.0 machine")

	// Another device's history is its own.
	snapshot(other, nil, zip)
	snapshot(other, nil)
	if got, err := f.st.SoftwareChanges(f.ctx, other, 0); err != nil || len(got) != 1 || got[0].Change != "removed" {
		t.Fatalf("other device: %+v, %v", got, err)
	}
	expect("another device's changes")

	// Retention removes only what is older than the cutoff; 0 keeps all.
	if n, err := f.st.PurgeSoftwareChanges(f.ctx, time.Now(), 0); err != nil || n != 0 {
		t.Fatalf("days=0 purged %d, %v", n, err)
	}
	if _, err := f.st.pool.Exec(f.ctx, `UPDATE software_changes SET observed_at = now() - interval '500 days' WHERE agent_id=$1 AND name='Chrome'`, agent); err != nil {
		t.Fatal(err)
	}
	if n, err := f.st.PurgeSoftwareChanges(f.ctx, time.Now(), 400); err != nil || n != 2 {
		t.Fatalf("purged %d, want the 2 old Chrome rows (%v)", n, err)
	}
}
