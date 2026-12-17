package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/p1ngu/rmm/internal/store"
)

// software_catalog is the Software screen for a model: the same catalog, built
// by the same store functions, cut down to what fits in a context window.
//
// The caps exist because the fleet does not stop growing: a few thousand
// machines hold tens of thousands of distinct entries, and a model handed all
// of them has no room left to answer with. Each cap says what it left out and
// how to ask for it, so a truncated answer is never mistaken for a whole one.
const (
	maxCatalogEntries  = 100
	maxCatalogVersions = 12
	maxCatalogInstalls = 500
)

// catalogEntry is a catalog row as the model receives it: the store's row, plus
// how many versions the cap removed from it.
type catalogEntry struct {
	store.SoftwareApp
	MoreVersions int `json:"more_versions,omitempty"`
}

func softwareCatalogTool(ctx context.Context, tc ToolContext, args json.RawMessage) (any, error) {
	var in struct {
		Match            string  `json:"match"`
		Kind             string  `json:"kind"`
		MultipleVersions bool    `json:"multiple_versions"`
		Name             string  `json:"name"`
		Publisher        *string `json:"publisher"`
		ScopeType        string  `json:"scope_type"`
		ScopeID          string  `json:"scope_id"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, err
	}
	// As in inventory_report: the requested scope is ANDed with the caller's
	// own in the query, so naming another tenant narrows the answer to nothing.
	f := store.ReportFilter{ScopeUserID: tc.ScopeUserID}
	switch in.ScopeType {
	case "client", "site", "group":
		if in.ScopeID == "" {
			return nil, fmt.Errorf("scope_id is required when scope_type is set")
		}
		f.ScopeType, f.ScopeID = in.ScopeType, in.ScopeID
	case "":
		// whole in-scope fleet
	default:
		return nil, fmt.Errorf("unknown scope_type %q", in.ScopeType)
	}
	switch in.Kind {
	case "", "all", store.SoftwareApplication, store.SoftwareComponent:
	default:
		return nil, fmt.Errorf(`kind must be "application", "component" or "all"`)
	}

	if name := strings.TrimSpace(in.Name); name != "" {
		// One entry's devices. The kind is applied only when the model gave one:
		// it is naming an entry here, and the default that keeps a listing short
		// would silently drop the machines of an entry filed as a component.
		ref := store.SoftwareRef{Name: name, Publisher: in.Publisher}
		if in.Kind != "all" {
			ref.Kind = in.Kind
		}
		if err := ref.Validate(); err != nil {
			return nil, err
		}
		installs, err := tc.Store.SoftwareInstalls(ctx, f, ref)
		if err != nil {
			return nil, err
		}
		out := map[string]any{"name": name, "total": len(installs), "installs": installs}
		switch {
		case len(installs) == 0:
			out["note"] = "No in-scope device reports this entry. Names and publishers are matched exactly — " +
				"call software_catalog with match to see how it is listed."
		case len(installs) > maxCatalogInstalls:
			out["installs"] = installs[:maxCatalogInstalls]
			out["truncated"] = true
			out["note"] = fmt.Sprintf("showing the first %d of %d installs. Narrow with scope_type and scope_id "+
				"to read the rest.", maxCatalogInstalls, len(installs))
		}
		return out, nil
	}
	if in.Publisher != nil {
		return nil, fmt.Errorf("publisher is only read together with name; use match to search by publisher")
	}

	cat, err := tc.Store.SoftwareCatalog(ctx, f)
	if err != nil {
		return nil, err
	}
	query := store.SoftwareQuery{Kind: in.Kind, Match: in.Match, MultipleVersions: in.MultipleVersions}
	switch in.Kind {
	case "":
		query.Kind = store.SoftwareApplication
	case "all":
		query.Kind = ""
	}
	kept := query.Filter(cat.Apps)
	shown := kept
	if len(shown) > maxCatalogEntries {
		shown = shown[:maxCatalogEntries]
	}
	entries := make([]catalogEntry, 0, len(shown))
	for _, app := range shown {
		entry := catalogEntry{SoftwareApp: app}
		if len(app.Versions) > maxCatalogVersions {
			entry.Versions = app.Versions[:maxCatalogVersions]
			entry.MoreVersions = len(app.Versions) - maxCatalogVersions
		}
		entries = append(entries, entry)
	}

	notes := []string{"devices is distinct devices, counted in the database. versions are ordered highest " +
		"first by how they read, which is not a claim about release dates. Pass name (and publisher) to " +
		"list the devices behind one entry."}
	out := map[string]any{
		"software": entries,
		"total":    len(kept),
		"counts":   store.SoftwareKindCounts(cat.Apps),
		"coverage": cat.Coverage,
	}
	if len(kept) > len(shown) {
		out["truncated"] = true
		notes = append(notes, fmt.Sprintf("Showing the %d most widely installed of %d entries; narrow with "+
			"match, multiple_versions or a scope to see the rest.", len(shown), len(kept)))
	}
	if silent := cat.Coverage.Devices - cat.Coverage.Reporting; silent > 0 {
		notes = append(notes, fmt.Sprintf("%d of %d in-scope devices have reported no software and are "+
			"absent from every count: that is not evidence of what they have installed.",
			silent, cat.Coverage.Devices))
	}
	out["note"] = strings.Join(notes, " ")
	return out, nil
}
