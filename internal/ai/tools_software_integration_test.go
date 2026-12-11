package ai

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/p1ngu/rmm/internal/store"
)

type catalogAnswer struct {
	Software []struct {
		Name         string                  `json:"name"`
		Kind         string                  `json:"kind"`
		Devices      int                     `json:"devices"`
		Versions     []store.SoftwareVersion `json:"versions"`
		MoreVersions int                     `json:"more_versions"`
	} `json:"software"`
	Total     int                     `json:"total"`
	Counts    map[string]int          `json:"counts"`
	Coverage  store.SoftwareCoverage  `json:"coverage"`
	Truncated bool                    `json:"truncated"`
	Installs  []store.SoftwareInstall `json:"installs"`
	Error     string                  `json:"error"`
}

func softwareCatalog(t *testing.T, f scopeFixture, args map[string]any) (catalogAnswer, string) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	res := Execute(f.ctx, f.scopedContext(), "software_catalog", raw)
	var out catalogAnswer
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
		t.Fatalf("software_catalog output is not readable: %v (%s)", err, res.Output)
	}
	if out.Error != "" {
		t.Fatalf("software_catalog(%s): %s", raw, out.Error)
	}
	return out, res.Output
}

// The catalog answers with counts, and a count that quietly included another
// tenant's machines is worse than a leaked row: nothing in it shows the extra
// data. Both tenants report the same application here, at different versions,
// so any leak changes a number or adds a version.
func TestSoftwareCatalogStaysInsideTheScopeIntegration(t *testing.T) {
	f := newScopeFixture(t)
	inventory := func(agentID, software string) {
		t.Helper()
		if err := f.st.UpsertInventory(f.ctx, agentID, []byte(`{"software":`+software+`}`)); err != nil {
			t.Fatal(err)
		}
	}
	inventory(f.mineAgent, `[{"name":"tailscale","version":"1.80.0","manufacturer":"Tailscale Inc."},
		{"name":"libtailscale1","version":"1.80.0","manufacturer":"Tailscale Inc."}]`)
	inventory(f.theirAgent, `[{"name":"tailscale","version":"1.66.4","manufacturer":"Tailscale Inc."},
		{"name":"their-only-tool","version":"3.0","manufacturer":"Someone"}]`)

	// The default lists applications, counted over the caller's one machine.
	got, raw := softwareCatalog(t, f, map[string]any{})
	if got.Total != 1 || len(got.Software) != 1 || got.Software[0].Name != "tailscale" || got.Software[0].Devices != 1 {
		t.Fatalf("scoped catalog = %s, want tailscale on 1 device and nothing else", raw)
	}
	if len(got.Software[0].Versions) != 1 || got.Software[0].Versions[0].Version != "1.80.0" {
		t.Fatalf("the other tenant's version is in the answer: %s", raw)
	}
	if got.Coverage != (store.SoftwareCoverage{Devices: 1, Reporting: 1}) {
		t.Fatalf("coverage = %+v, want the caller's one machine", got.Coverage)
	}
	// The library is counted as left out, and listed when asked for.
	if got.Counts[store.SoftwareApplication] != 1 || got.Counts[store.SoftwareComponent] != 1 {
		t.Fatalf("counts = %v, want 1 application and 1 component", got.Counts)
	}
	if all, raw := softwareCatalog(t, f, map[string]any{"kind": "all"}); all.Total != 2 {
		t.Fatalf("kind=all = %s, want both entries", raw)
	}
	if _, raw := softwareCatalog(t, f, map[string]any{"kind": "all", "match": "their-only"}); strings.Contains(raw, "their-only-tool") {
		t.Fatalf("a search found another tenant's software: %s", raw)
	}

	// Who has it: the caller's machine, by name, and not the other tenant's.
	who, raw := softwareCatalog(t, f, map[string]any{"name": "tailscale", "publisher": "Tailscale Inc."})
	if len(who.Installs) != 1 || who.Installs[0].Hostname != f.mineHost || strings.Contains(raw, f.theirHost) {
		t.Fatalf("installs = %s, want only %s", raw, f.mineHost)
	}
	// The publisher is optional, for a model that only knows the name.
	if who, raw := softwareCatalog(t, f, map[string]any{"name": "tailscale"}); len(who.Installs) != 1 {
		t.Fatalf("installs under any publisher = %s", raw)
	}

	// Aimed straight at the other tenant, in both modes.
	for _, args := range []map[string]any{
		{"scope_type": "client", "scope_id": f.theirClient},
		{"scope_type": "client", "scope_id": f.theirClient, "kind": "all"},
		{"scope_type": "client", "scope_id": f.theirClient, "name": "tailscale"},
		{"name": "their-only-tool"},
	} {
		got, raw := softwareCatalog(t, f, args)
		if got.Total != 0 || len(got.Software) != 0 || len(got.Installs) != 0 ||
			strings.Contains(raw, f.theirHost) || strings.Contains(raw, "1.66.4") {
			t.Fatalf("software_catalog(%v) answered across tenants: %s", args, raw)
		}
	}
}

// A model cannot be handed a whole fleet. What the caps remove is counted in
// the answer, so a short list is never read as a complete one.
func TestSoftwareCatalogCapsWhatItReturnsIntegration(t *testing.T) {
	f := newScopeFixture(t)
	var entries []string
	for i := 0; i < maxCatalogEntries+5; i++ {
		entries = append(entries, fmt.Sprintf(`{"name":"tool-%03d","version":"1.0","manufacturer":"Vendor"}`, i))
	}
	// One entry present at more versions than an answer carries.
	for i := 0; i < maxCatalogVersions+3; i++ {
		entries = append(entries, fmt.Sprintf(`{"name":"many-versions","version":"2.%d","manufacturer":"Vendor"}`, i))
	}
	if err := f.st.UpsertInventory(f.ctx, f.mineAgent, []byte(`{"software":[`+strings.Join(entries, ",")+`]}`)); err != nil {
		t.Fatal(err)
	}

	got, raw := softwareCatalog(t, f, map[string]any{})
	if !got.Truncated || len(got.Software) != maxCatalogEntries || got.Total != maxCatalogEntries+6 {
		t.Fatalf("a long catalog: %d entries shown, total %d, truncated %v", len(got.Software), got.Total, got.Truncated)
	}
	if !strings.Contains(raw, "narrow with match") {
		t.Fatalf("a truncated answer does not say how to see the rest: %s", raw)
	}

	// Narrowed, it fits — and the entry with too many versions says how many
	// it is not showing, keeping the highest.
	one, raw := softwareCatalog(t, f, map[string]any{"match": "many-versions"})
	if one.Truncated || len(one.Software) != 1 {
		t.Fatalf("a narrowed catalog = %s", raw)
	}
	entry := one.Software[0]
	if len(entry.Versions) != maxCatalogVersions || entry.MoreVersions != 3 ||
		entry.Versions[0].Version != fmt.Sprintf("2.%d", maxCatalogVersions+2) {
		t.Fatalf("version cap = %+v (more: %d)", entry.Versions, entry.MoreVersions)
	}
	// multiple_versions keeps what has drifted and drops the rest.
	if drift, raw := softwareCatalog(t, f, map[string]any{"multiple_versions": true}); drift.Total != 1 || drift.Software[0].Name != "many-versions" {
		t.Fatalf("multiple_versions = %s", raw)
	}
}
