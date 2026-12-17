package ai

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/p1ngu/rmm/internal/models"
	"github.com/p1ngu/rmm/internal/store"
)

// The catalog is the software report regrouped, so it is offered with the same
// permission and classed as the same kind of read.
func TestSoftwareCatalogFollowsReportsView(t *testing.T) {
	offered := func(perms map[string]bool) bool {
		for _, tool := range ToolsForPermissions(perms) {
			if tool.Function.Name == "software_catalog" {
				return true
			}
		}
		return false
	}
	if !offered(map[string]bool{models.PermReportsView: true}) {
		t.Fatal("reports.view must offer software_catalog")
	}
	if offered(map[string]bool{models.PermDevicesView: true}) {
		t.Fatal("software_catalog offered without reports.view")
	}
	if class, ok := ToolRiskClass("software_catalog"); !ok || class != ClassConsoleRead {
		t.Fatalf("software_catalog is classed %q, want a console read", class)
	}

	// Without the permission the call is refused before it reads anything: the
	// context below has no store to read from.
	res := Execute(context.Background(), ToolContext{Permissions: map[string]bool{models.PermDevicesView: true}},
		"software_catalog", json.RawMessage(`{}`))
	if !strings.Contains(res.Output, "missing permission: "+models.PermReportsView) {
		t.Fatalf("software_catalog ran without reports.view: %s", res.Output)
	}
}

// Arguments a model got wrong are answered with what was wrong, not with a
// catalog built from a guess at what it meant. None of these reaches the
// store, which is why this needs no database.
func TestSoftwareCatalogRejectsBadArguments(t *testing.T) {
	tc := ToolContext{Permissions: map[string]bool{models.PermReportsView: true}}
	for args, want := range map[string]string{
		`{"kind":"apps"}`:                                                   `kind must be`,
		`{"scope_type":"client"}`:                                           `scope_id is required`,
		`{"scope_type":"tenant","scope_id":"x"}`:                            `unknown scope_type`,
		`{"publisher":"Google LLC"}`:                                        `publisher is only read together with name`,
		`{"name":"Google Chrome","kind":"plumbing"}`:                        `kind must be`,
		`{"name":"bad\u0000name"}`:                                          `name contains invalid characters`,
		`{"name":"Google Chrome","publisher":"a\u0000"}`:                    `publisher contains invalid characters`,
		`{"name":"` + strings.Repeat("a", store.MaxSoftwareRefLen+1) + `"}`: `name must be at most`,
	} {
		res := Execute(context.Background(), tc, "software_catalog", json.RawMessage(args))
		if !strings.Contains(res.Output, want) {
			t.Errorf("software_catalog(%s) = %s, want an error containing %q", args, res.Output, want)
		}
	}
}
