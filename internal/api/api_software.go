package api

import (
	"net/http"
	"strings"

	"github.com/p1ngu/rmm/internal/store"
)

// Software catalog: the fleet by application rather than by machine. It reads
// the same inventory as the software report and takes the same permission and
// the same ?scope=&id= filter, checked the same way, so it shows nothing the
// report would not: only the grouping differs.

// softwareKindParam reads ?kind= as the kind to keep, "" meaning both. absent
// is what a request that does not say gets. An unknown value is refused rather
// than read as "all": a typo must not be how a caller ends up with four times
// the rows it meant to ask for.
func softwareKindParam(r *http.Request, absent string) (string, bool) {
	switch kind := r.URL.Query().Get("kind"); kind {
	case "":
		return absent, true
	case "all":
		return "", true
	case store.SoftwareApplication, store.SoftwareComponent:
		return kind, true
	}
	return "", false
}

func (s *Server) listSoftware(w http.ResponseWriter, r *http.Request) {
	// Applications unless asked: they are what the list is for, and on a real
	// fleet the components outnumber them several times over.
	kind, ok := softwareKindParam(r, store.SoftwareApplication)
	if !ok {
		writeErr(w, http.StatusBadRequest, "kind must be application, component or all")
		return
	}
	f, ok := s.checkedReportFilter(w, r)
	if !ok {
		return
	}
	cat, err := s.store.SoftwareCatalog(r.Context(), f)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	// The counts cover both kinds whichever was asked for, so a screen showing
	// applications can say how much it is leaving out.
	writeJSON(w, http.StatusOK, map[string]any{
		"software": store.SoftwareQuery{Kind: kind}.Filter(cat.Apps),
		"counts":   store.SoftwareKindCounts(cat.Apps),
		"coverage": cat.Coverage,
	})
}

func (s *Server) listSoftwareInstalls(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ref := store.SoftwareRef{Name: strings.TrimSpace(q.Get("name"))}
	if ref.Name == "" {
		writeErr(w, http.StatusBadRequest, "name is required")
		return
	}
	// An absent publisher means "whoever published it"; an empty one is a real
	// value, the entries that report no publisher at all.
	if q.Has("publisher") {
		publisher := strings.TrimSpace(q.Get("publisher"))
		ref.Publisher = &publisher
	}
	if err := ref.Validate(); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var ok bool
	if ref.Kind, ok = softwareKindParam(r, ""); !ok {
		writeErr(w, http.StatusBadRequest, "kind must be application, component or all")
		return
	}
	f, ok := s.checkedReportFilter(w, r)
	if !ok {
		return
	}
	rows, err := s.store.SoftwareInstalls(r.Context(), f, ref)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"installs": rows})
}
