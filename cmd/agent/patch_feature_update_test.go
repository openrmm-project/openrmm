package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/p1ngu/rmm/internal/protocol"
)

// Windows Update reports category names in the endpoint's display language, so
// the classification goes by category ID: a Portuguese Windows still yields
// security and upgrade.
func TestClassifyWindowsUsesCategoryIDs(t *testing.T) {
	cases := []struct {
		name, severity, categories, ids, want string
	}{
		{"feature update", "", "Upgrades,Windows 11", "3689BDC8-B205-4AF4-8D4A-A63924C5E9D5,72e7624a-5b00-45d2-b92f-e561c0a6a160", protocol.PatchUpgrade},
		{"translated feature update", "", "Atualizações,Windows 11", "3689bdc8-b205-4af4-8d4a-a63924c5e9d5", protocol.PatchUpgrade},
		{"translated security update", "Important", "Atualizações de Segurança,Windows 11", "0fa1201d-4330-4fa8-8ae9-b877473b6441", protocol.PatchSecurity},
		{"english name without ids", "Important", "Security Updates", "", protocol.PatchSecurity},
		{"critical by severity", "Critical", "Atualizações críticas", "e6cf1350-c01b-414d-a61f-263d14d133b4", protocol.PatchCritical},
		{"no severity", "", "Updates", "cd5ffd1e-e932-4e3a-bf74-18bf0b1bbd83", protocol.PatchOther},
	}
	for _, c := range cases {
		if got := classifyWindows(c.severity, c.categories, c.ids); got != c.want {
			t.Errorf("%s: classifyWindows = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestParseWindowsPatchOutputReadsCategoryIDs(t *testing.T) {
	out := `[{"identifier":"KB5050001","title":"Windows 11, version 25H2","severity":"","categories":"Atualizações,Windows 11","categoryIds":"3689bdc8-b205-4af4-8d4a-a63924c5e9d5","kb":"KB5050001","reboot":true},` +
		`{"identifier":"KB5050002","title":"Atualização de Segurança","severity":"Important","categories":"Atualizações de Segurança","categoryIds":"0fa1201d-4330-4fa8-8ae9-b877473b6441","kb":"KB5050002","reboot":true}]`
	items, err := parseWindowsPatchOutput(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].Classification != protocol.PatchUpgrade || items[1].Classification != protocol.PatchSecurity {
		t.Fatalf("items = %+v", items)
	}
}

func TestWindowsScanReportsCategoryIDs(t *testing.T) {
	if !strings.Contains(wuaScanPS, "$c.CategoryID") || !strings.Contains(wuaScanPS, "categoryIds") {
		t.Fatal("the scan script must report each update's category IDs")
	}
}

// A request of feature updates only gets the longer limit; everything else,
// and an older server that never sets the field, keeps 45 minutes.
func TestInstallTimeout(t *testing.T) {
	if got := installTimeout(protocol.PatchInstallMsg{Identifiers: []string{"KB1"}}); got != 45*time.Minute {
		t.Fatalf("patches: %v", got)
	}
	if got := installTimeout(protocol.PatchInstallMsg{Identifiers: []string{"KB2"}, FeatureUpdates: true}); got != 6*time.Hour {
		t.Fatalf("feature updates: %v", got)
	}
}

// An install stopped at its limit says so, instead of only the exit status
// of the package manager that was stopped.
func TestMarkTimedOut(t *testing.T) {
	results := []protocol.PatchResultItem{
		{Identifier: "KB1", Success: true},
		{Identifier: "KB2", Error: "wua install failed: exit status 1"},
		{Identifier: "KB3"},
	}
	markTimedOut(results, context.DeadlineExceeded, 6*time.Hour)
	if results[0].Error != "" {
		t.Fatalf("a successful result changed: %+v", results[0])
	}
	if got := results[1].Error; got != "the install did not finish within 6 hours: wua install failed: exit status 1" {
		t.Fatalf("failed result: %q", got)
	}
	if got := results[2].Error; got != "the install did not finish within 6 hours" {
		t.Fatalf("failed result without an error: %q", got)
	}

	other := []protocol.PatchResultItem{{Identifier: "KB4", Error: "wua install failed: exit status 1"}}
	markTimedOut(other, nil, patchInstallTimeout)
	markTimedOut(other, errors.New("canceled"), patchInstallTimeout)
	if got := other[0].Error; got != "wua install failed: exit status 1" {
		t.Fatalf("an install that did not time out changed: %q", got)
	}
	short := []protocol.PatchResultItem{{Identifier: "KB5"}}
	markTimedOut(short, context.DeadlineExceeded, patchInstallTimeout)
	if got := short[0].Error; got != "the install did not finish within 45 minutes" {
		t.Fatalf("45-minute limit: %q", got)
	}
}
