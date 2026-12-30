package store

import (
	"testing"

	"github.com/google/uuid"
)

// The catalog counts devices, so these run against a real database: the
// claims worth testing — one device counted once, one application joined
// across platforms, nothing from another tenant — are all properties of the
// query, and none of them is visible in its text.

type softwareFixture struct {
	reportFixture
	mac, win, bare string // agent ids in the scoped user's client
}

// newSoftwareFixture adds, to the two Linux machines of the report fixture
// (one per tenant, both reporting nginx), a Mac and a Windows machine in the
// scoped tenant that share an application, and a machine that has reported
// nothing.
func newSoftwareFixture(t *testing.T) softwareFixture {
	t.Helper()
	f := softwareFixture{reportFixture: newReportFixture(t)}
	suffix := uuid.NewString()
	agent := func(host, os string) string {
		t.Helper()
		a, err := f.st.CreateAgent(f.ctx, host+"-"+suffix, os, "arm64", "1.0.0", "tok-"+host+"-"+suffix, &f.mineSiteID, nil)
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	f.mac, f.win, f.bare = agent("mac", "darwin"), agent("win", "windows"), agent("bare", "linux")

	inventories := map[string]string{
		// The Mac reports the signing identity as the publisher, two versions
		// of one tool, a system bundle, an unsigned bundle — for which macOS
		// has only the word "unknown" — and entries with nothing to group by.
		f.mac: `{"software":[
			{"name":"Google Chrome","version":"158.0.8127.108","manufacturer":"Developer ID Application: Google LLC (EQHXZ8M8AV)"},
			{"name":"claude","version":"2.1.284","manufacturer":"Developer ID Application: Anthropic PBC (Q6L2SF6YDW)"},
			{"name":"claude","version":"2.1.337","manufacturer":"Developer ID Application: Anthropic PBC (Q6L2SF6YDW)"},
			{"name":"Spotlight","version":"3.0","manufacturer":"macOS Software Signing"},
			{"name":"Field Notes","version":"0.4","manufacturer":"unknown"},
			{"name":"  ","version":"1.0","manufacturer":"nobody"},
			{"version":"1.0"},
			"not an object"
		]}`,
		// Windows names the same application's publisher plainly, and lists it
		// in both registry views. The installer of another named no publisher.
		f.win: `{"software":[
			{"name":"Google Chrome","version":"159.0.8154.58","manufacturer":"Google LLC"},
			{"name":"Google Chrome","version":"159.0.8154.58","manufacturer":"Google LLC"},
			{"name":"Microsoft Visual C++ 2013 Redistributable (x64) - 12.0.40664","version":"12.0.40664.0","manufacturer":"Microsoft Corporation"},
			{"name":"libcamera","version":"0.3.0","manufacturer":"Acme"},
			{"name":"Field Notes","version":"0.4"}
		]}`,
		// The scoped tenant's Linux machine keeps the report fixture's nginx and
		// gains a package of the same name and publisher as the Windows entry
		// above: a library by Linux naming, an ordinary application on Windows.
		f.mineAgentID: `{"software":[
			{"name":"nginx","version":"1.25.0","manufacturer":"nginx"},
			{"name":"libcamera","version":"0.2.0","manufacturer":"Acme"}
		]}`,
		// An inventory without a software list is a device that reports nothing.
		f.bare: `{"cpu_model":"Xeon","software":"none"}`,
	}
	for id, inv := range inventories {
		if err := f.st.UpsertInventory(f.ctx, id, []byte(inv)); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func findSoftware(apps []SoftwareApp, name, publisher string) *SoftwareApp {
	for i := range apps {
		if apps[i].Name == name && apps[i].Publisher == publisher {
			return &apps[i]
		}
	}
	return nil
}

func TestSoftwareCatalogIntegration(t *testing.T) {
	f := newSoftwareFixture(t)
	cat, err := f.st.SoftwareCatalog(f.ctx, ReportFilter{})
	if err != nil {
		t.Fatal(err)
	}

	// One application, reported under two spellings of its publisher from two
	// operating systems, is one row covering both machines.
	chrome := findSoftware(cat.Apps, "Google Chrome", "Google LLC")
	if chrome == nil {
		t.Fatalf("the Mac's signing identity was not reduced to the publisher: %+v", cat.Apps)
	}
	if chrome.Devices != 2 || len(chrome.OS) != 2 || chrome.OS[0] != "darwin" || chrome.OS[1] != "windows" {
		t.Errorf("Chrome = %+v, want 2 devices on darwin and windows", chrome)
	}
	if len(chrome.Versions) != 2 || chrome.Versions[0] != (SoftwareVersion{"159.0.8154.58", 1}) || chrome.Versions[1] != (SoftwareVersion{"158.0.8127.108", 1}) {
		t.Errorf("Chrome versions = %+v, want the higher first and the duplicate registry entry counted once", chrome.Versions)
	}
	if findSoftware(cat.Apps, "Google Chrome", "Developer ID Application: Google LLC (EQHXZ8M8AV)") != nil {
		t.Error("the raw signing identity is still a row of its own")
	}

	// Two versions on one machine are one device.
	claude := findSoftware(cat.Apps, "claude", "Anthropic PBC")
	if claude == nil || claude.Devices != 1 || len(claude.Versions) != 2 {
		t.Errorf("claude = %+v, want 1 device holding 2 versions", claude)
	}

	// Both tenants' Linux machines report nginx.
	if nginx := findSoftware(cat.Apps, "nginx", "nginx"); nginx == nil || nginx.Devices != 2 || nginx.Kind != SoftwareApplication {
		t.Errorf("nginx = %+v, want an application on 2 devices", nginx)
	}

	// Components are classified, not dropped.
	if spotlight := findSoftware(cat.Apps, "Spotlight", "macOS Software Signing"); spotlight == nil || spotlight.Kind != SoftwareComponent {
		t.Errorf("Spotlight = %+v, want a component", spotlight)
	}
	redist := findSoftware(cat.Apps, "Microsoft Visual C++ 2013 Redistributable (x64) - 12.0.40664", "Microsoft Corporation")
	if redist == nil || redist.Kind != SoftwareComponent {
		t.Errorf("the redistributable = %+v, want a component", redist)
	}

	// One name that is a library on Linux and an application on Windows is two
	// rows, each counting its own platform's machine.
	kinds := map[string]SoftwareApp{}
	for _, app := range cat.Apps {
		if app.Name == "libcamera" && app.Publisher == "Acme" {
			kinds[app.Kind] = app
		}
	}
	if a, c := kinds[SoftwareApplication], kinds[SoftwareComponent]; len(kinds) != 2 ||
		a.Devices != 1 || len(a.OS) != 1 || a.OS[0] != "windows" ||
		c.Devices != 1 || len(c.OS) != 1 || c.OS[0] != "linux" {
		t.Errorf("libcamera = %+v, want an application on windows and a component on linux", kinds)
	}

	// An unsigned bundle on the Mac and an installer that named no publisher on
	// Windows are one application without a publisher, not a second product of
	// a vendor called "unknown".
	notes := findSoftware(cat.Apps, "Field Notes", "")
	if notes == nil || notes.Devices != 2 || len(notes.OS) != 2 || notes.Kind != SoftwareApplication {
		t.Errorf("Field Notes = %+v, want one application without a publisher on 2 devices", notes)
	}

	// Entries with no name have nothing to be listed under, and nothing is
	// listed under the word macOS uses for "no signature".
	for _, app := range cat.Apps {
		if app.Name == "" || app.Publisher == "nobody" || app.Publisher == "unknown" {
			t.Errorf("an entry with nothing to group by became a row: %+v", app)
		}
	}
	if len(cat.Apps) != 8 {
		t.Errorf("catalog has %d rows, want 8: %+v", len(cat.Apps), cat.Apps)
	}

	// Five devices exist; the one that sent no software list is not reporting.
	if cat.Coverage != (SoftwareCoverage{Devices: 5, Reporting: 4}) {
		t.Errorf("coverage = %+v, want 4 of 5 reporting", cat.Coverage)
	}
}

func TestSoftwareCatalogRespectsScopeIntegration(t *testing.T) {
	f := newSoftwareFixture(t)

	// A technician restricted to one client: the other client's machine is not
	// counted, in the rows or in the coverage.
	scoped, err := f.st.SoftwareCatalog(f.ctx, ReportFilter{ScopeUserID: f.scopedUser})
	if err != nil {
		t.Fatal(err)
	}
	if nginx := findSoftware(scoped.Apps, "nginx", "nginx"); nginx == nil || nginx.Devices != 1 {
		t.Errorf("a scoped catalog counted another tenant's machine: %+v", nginx)
	}
	if scoped.Coverage != (SoftwareCoverage{Devices: 4, Reporting: 3}) {
		t.Errorf("scoped coverage = %+v, want 3 of 4", scoped.Coverage)
	}

	// Naming the other tenant in the filter does not widen the scope.
	escape, err := f.st.SoftwareCatalog(f.ctx, ReportFilter{ScopeUserID: f.scopedUser, ScopeType: "client", ScopeID: f.theirClientID})
	if err != nil {
		t.Fatal(err)
	}
	if len(escape.Apps) != 0 || escape.Coverage != (SoftwareCoverage{}) {
		t.Errorf("a cross-tenant filter was answered: %+v %+v", escape.Apps, escape.Coverage)
	}

	// The same filter is honoured for someone entitled to it.
	theirs, err := f.st.SoftwareCatalog(f.ctx, ReportFilter{ScopeUserID: f.fullUser, ScopeType: "client", ScopeID: f.theirClientID})
	if err != nil {
		t.Fatal(err)
	}
	if len(theirs.Apps) != 1 || theirs.Apps[0].Name != "nginx" || theirs.Apps[0].Devices != 1 || theirs.Coverage != (SoftwareCoverage{Devices: 1, Reporting: 1}) {
		t.Errorf("the client filter returned %+v %+v, want that client's nginx alone", theirs.Apps, theirs.Coverage)
	}
}

func TestSoftwareInstallsIntegration(t *testing.T) {
	f := newSoftwareFixture(t)
	by := func(publisher string) *string { return &publisher }
	installs := func(filter ReportFilter, ref SoftwareRef) []SoftwareInstall {
		t.Helper()
		rows, err := f.st.SoftwareInstalls(f.ctx, filter, ref)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}

	// Asked for by the publisher the catalog shows, the Mac's install is found
	// under the identity it was reported with.
	chrome := installs(ReportFilter{}, SoftwareRef{Name: "Google Chrome", Publisher: by("Google LLC")})
	if len(chrome) != 2 {
		t.Fatalf("Chrome installs = %+v, want the Mac and the Windows machine once each", chrome)
	}
	byDevice := map[string]SoftwareInstall{}
	for _, in := range chrome {
		byDevice[in.DeviceID] = in
	}
	if byDevice[f.mac].Version != "158.0.8127.108" || byDevice[f.mac].OS != "darwin" ||
		byDevice[f.win].Version != "159.0.8154.58" || byDevice[f.win].OS != "windows" {
		t.Errorf("Chrome installs = %+v", chrome)
	}
	for _, in := range chrome {
		if in.Hostname == "" || in.Client == "" || in.Site == "" || in.CollectedAt == nil || in.CollectedAt.IsZero() {
			t.Errorf("an install is missing where or when it was seen: %+v", in)
		}
		if in.Publisher != "Google LLC" {
			t.Errorf("an install names the raw publisher %q, not the one the catalog shows", in.Publisher)
		}
	}

	// A caller that knows only the name still finds it, under any publisher.
	if anyone := installs(ReportFilter{}, SoftwareRef{Name: "Google Chrome"}); len(anyone) != 2 {
		t.Errorf("Chrome under any publisher = %+v, want both machines", anyone)
	}

	// A device with two versions is listed once per version.
	claude := installs(ReportFilter{}, SoftwareRef{Name: "claude", Publisher: by("Anthropic PBC")})
	if len(claude) != 2 || claude[0].DeviceID != f.mac || claude[1].DeviceID != f.mac || claude[0].Version == claude[1].Version {
		t.Errorf("claude installs = %+v, want the Mac at both versions", claude)
	}

	// The name is matched whole, and a publisher that is given is part of the
	// identity — an empty one included: it asks for entries reporting none.
	for _, miss := range []SoftwareRef{
		{Name: "Google", Publisher: by("Google LLC")},
		{Name: "Google Chrome", Publisher: by("")},
		{Name: "google chrome", Publisher: by("Google LLC")},
		{Name: "%", Publisher: by("Google LLC")},
		{Name: "%"},
	} {
		if rows := installs(ReportFilter{}, miss); len(rows) != 0 {
			t.Errorf("SoftwareInstalls(%+v) = %+v, want nothing", miss, rows)
		}
	}

	// No publisher is a publisher to ask for, and the Mac's "unknown" answers to
	// it: the list behind that catalog row is both machines, neither labelled
	// with the placeholder. Nothing is filed under the placeholder itself.
	notes := installs(ReportFilter{}, SoftwareRef{Name: "Field Notes", Publisher: by("")})
	if len(notes) != 2 || notes[0].Publisher != "" || notes[1].Publisher != "" || notes[0].DeviceID == notes[1].DeviceID {
		t.Errorf("Field Notes without a publisher = %+v, want the Mac and the Windows machine", notes)
	}
	if rows := installs(ReportFilter{}, SoftwareRef{Name: "Field Notes", Publisher: by("unknown")}); len(rows) != 0 {
		t.Errorf(`Field Notes by "unknown" = %+v, want nothing`, rows)
	}

	// A catalog row is one kind. Passing it keeps the list to the machines that
	// row counted, when the other platform files the same name differently.
	libcamera := SoftwareRef{Name: "libcamera", Publisher: by("Acme")}
	if both := installs(ReportFilter{}, libcamera); len(both) != 2 {
		t.Errorf("libcamera of either kind = %+v, want the Linux and the Windows machine", both)
	}
	libcamera.Kind = SoftwareApplication
	if apps := installs(ReportFilter{}, libcamera); len(apps) != 1 || apps[0].DeviceID != f.win {
		t.Errorf("libcamera as an application = %+v, want the Windows machine alone", apps)
	}
	libcamera.Kind = SoftwareComponent
	if parts := installs(ReportFilter{}, libcamera); len(parts) != 1 || parts[0].DeviceID != f.mineAgentID {
		t.Errorf("libcamera as a component = %+v, want the Linux machine alone", parts)
	}

	// Scope: the restricted technician sees their own nginx machine only, and
	// nothing by naming the other tenant.
	nginx := SoftwareRef{Name: "nginx", Publisher: by("nginx")}
	if mine := installs(ReportFilter{ScopeUserID: f.scopedUser}, nginx); len(mine) != 1 || mine[0].DeviceID != f.mineAgentID {
		t.Errorf("scoped nginx installs = %+v, want only the in-scope machine", mine)
	}
	escape := installs(ReportFilter{ScopeUserID: f.scopedUser, ScopeType: "client", ScopeID: f.theirClientID}, nginx)
	if len(escape) != 0 {
		t.Errorf("a cross-tenant filter listed installs: %+v", escape)
	}
}
