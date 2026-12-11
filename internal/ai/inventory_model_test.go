package ai

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// Agents report up to 3,000 software entries with removal handles. The model
// sees what it saw before: at most 600, without handles, told what was left out.
func TestInventoryForModelTrimsSoftware(t *testing.T) {
	var sw []string
	for i := 0; i < maxModelSoftware+25; i++ {
		sw = append(sw, fmt.Sprintf(`{"name":"pkg%04d","version":"1","manufacturer":"m","scope":"machine","handle":"dpkg:pkg%04d"}`, i, i))
	}
	raw := json.RawMessage(`{"hostname":"srv","cpu_cores":8,"software":[` + strings.Join(sw, ",") + `]}`)
	var got struct {
		Hostname string              `json:"hostname"`
		CPU      int                 `json:"cpu_cores"`
		Software []map[string]string `json:"software"`
		Omitted  int                 `json:"software_omitted"`
		Note     string              `json:"software_note"`
	}
	if err := json.Unmarshal(inventoryForModel(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got.Hostname != "srv" || got.CPU != 8 {
		t.Fatalf("the rest of the snapshot must be kept: %+v", got)
	}
	if len(got.Software) != maxModelSoftware || got.Omitted != 25 || !strings.Contains(got.Note, "inventory_report") {
		t.Fatalf("software %d, omitted %d, note %q", len(got.Software), got.Omitted, got.Note)
	}
	if _, ok := got.Software[0]["handle"]; ok || got.Software[0]["scope"] != "machine" {
		t.Fatalf("entry = %v; handles must be removed, scope kept", got.Software[0])
	}

	small := json.RawMessage(`{"software":[{"name":"a","handle":"reg:x"}]}`)
	if out := string(inventoryForModel(small)); strings.Contains(out, "handle") || strings.Contains(out, "omitted") {
		t.Fatalf("short list: %s", out)
	}
	for _, keep := range []string{`{"software":null}`, `{"hostname":"x"}`, `not json`} {
		if out := string(inventoryForModel(json.RawMessage(keep))); out != keep {
			t.Errorf("%s changed to %s", keep, out)
		}
	}
}
