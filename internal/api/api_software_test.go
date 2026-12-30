package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/p1ngu/rmm/internal/store"
)

// A name or publisher the database cannot compare is the caller's error: it is
// answered 400 with what was wrong, before any scope check or query runs. The
// server here has no store, so reaching the query would panic.
func TestListSoftwareInstallsRejectsInvalidRefs(t *testing.T) {
	long := strings.Repeat("a", store.MaxSoftwareRefLen+1)
	for _, tc := range []struct {
		query url.Values
		want  string
	}{
		{url.Values{"name": {"bad\x00name"}}, "name contains invalid characters"},
		{url.Values{"name": {"bad\xffname"}}, "name contains invalid characters"},
		{url.Values{"name": {long}}, "name must be at most"},
		{url.Values{"name": {"Google Chrome"}, "publisher": {"Google\x00LLC"}}, "publisher contains invalid characters"},
		{url.Values{"name": {"Google Chrome"}, "publisher": {long}}, "publisher must be at most"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/api/software/installs?"+tc.query.Encode(), nil)
		w := httptest.NewRecorder()
		(&Server{}).listSoftwareInstalls(w, r)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%v: status %d, want 400: %s", tc.query, w.Code, w.Body.String())
		}
		var body map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || !strings.Contains(body["error"], tc.want) {
			t.Fatalf("%v: body %s, want an error containing %q", tc.query, w.Body.String(), tc.want)
		}
	}
}
