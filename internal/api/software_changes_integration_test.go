package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/p1ngu/rmm/internal/store"
)

// The change log is per device and follows the caller's access scope like the
// inventory it comes from.
func TestSoftwareChangesAPIIntegration(t *testing.T) {
	f := newBulkFixture(t)
	snapshot := func(id, software string) {
		t.Helper()
		if err := f.st.UpsertInventory(f.ctx, id, []byte(`{"hostname":"pc","software_total":1,"software_truncated":false,"software":`+software+`}`)); err != nil {
			t.Fatal(err)
		}
	}
	snapshot(f.a1, `[{"name":"Chrome","version":"120","scope":"machine"}]`)
	snapshot(f.a1, `[{"name":"Chrome","version":"121","scope":"machine"}]`)
	snapshot(f.b1, `[{"name":"Secret App","version":"1","scope":"machine"}]`)
	snapshot(f.b1, `[]`)

	get := func(token, id string, status int) []store.SoftwareChange {
		t.Helper()
		rr := f.do(token, http.MethodGet, "/api/devices/"+id+"/software-changes", nil)
		if rr.Code != status {
			t.Fatalf("GET software-changes %s: %d %s, want %d", id, rr.Code, rr.Body.String(), status)
		}
		var out []store.SoftwareChange
		if status == http.StatusOK {
			if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}
	if got := get(f.admin, f.a1, http.StatusOK); len(got) != 2 || got[0].AgentID != f.a1 {
		t.Fatalf("admin sees %+v", got)
	}
	if got := get(f.scoped, f.a1, http.StatusOK); len(got) != 2 {
		t.Fatalf("scoped user, own client: %+v", got)
	}
	get(f.scoped, f.b1, http.StatusForbidden)
	get("", f.a1, http.StatusUnauthorized)
	if rr := f.do(f.admin, http.MethodGet, "/api/devices/"+f.a2+"/software-changes", nil); rr.Code != http.StatusOK || rr.Body.String() != "[]\n" && rr.Body.String() != "[]" {
		t.Fatalf("a device without changes must list none: %d %q", rr.Code, rr.Body.String())
	}
}
