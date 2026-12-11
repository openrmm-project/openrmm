package store

import (
	"reflect"
	"sort"
	"testing"
)

// The entries below have the shapes agents report. The classifier knows
// conventions, not products, so the cases are named by the convention they
// exercise; a rule that started matching by product name would have to add its
// product here and would show for what it is.
func TestSoftwareKind(t *testing.T) {
	tests := []struct {
		os, name, publisher string
		want                string
	}{
		// macOS: Apple's system signature decides, not the name.
		{"darwin", "Spotlight", "Software Signing", SoftwareComponent},
		{"darwin", "50onPaletteServer", "macOS Software Signing", SoftwareComponent},
		{"darwin", "System App", "apple", SoftwareComponent},
		{"darwin", "Calculator", " Software Signing ", SoftwareComponent},
		// App Store and Developer ID software is what someone installed, Apple's
		// own applications included. So is a bundle nobody signed: the catalog
		// hands it over without a publisher (see softwarePublisherExpr).
		{"darwin", "Keynote", "Apple Mac OS Application Signing", SoftwareApplication},
		{"darwin", "Google Chrome", "Google LLC", SoftwareApplication},
		{"darwin", "Microsoft Word", "", SoftwareApplication},
		// A bundle listed under its identifier has no display name to launch.
		{"darwin", "com.apple.ctcategories", "", SoftwareComponent},
		{"darwin", "group.is.workflow", "", SoftwareComponent},
		{"darwin", "com.microsoft.dlp.agent", "Microsoft Corporation", SoftwareComponent},
		// A product name with a dot in it is not an identifier, whatever it
		// ends in: an identifier starts with the domain.
		{"darwin", "draw.io", "JGraph Ltd", SoftwareApplication},
		{"darwin", "monday.com", "monday.com Ltd", SoftwareApplication},
		// Chromium and Electron helper bundles.
		{"darwin", "Slack Helper", "Slack Technologies, Inc.", SoftwareComponent},
		{"darwin", "Google Chrome Helper (GPU)", "Google LLC", SoftwareComponent},
		// "Helper" is a word of its own in those; a product whose name merely
		// ends in it is a product.
		{"darwin", "PrintHelper", "Example Corp", SoftwareApplication},
		// The unsigned templates macOS ships.
		{"darwin", "Automator Application Stub", "", SoftwareComponent},

		// Linux: the distribution's own packages are the operating system.
		{"linux", "bash", "Ubuntu Developers <ubuntu-devel-discuss@lists.ubuntu.com>", SoftwareComponent},
		{"linux", "apt", "APT Development Team <deity@lists.debian.org>", SoftwareComponent},
		{"linux", "nginx", "Red Hat, Inc.", SoftwareComponent},
		{"linux", "zypper", "SUSE LLC <https://www.suse.com/>", SoftwareComponent},
		// What came from a vendor's repository was installed by someone.
		{"linux", "docker-ce", "Docker <support@docker.com>", SoftwareApplication},
		{"linux", "tailscale", "Tailscale Inc <info@tailscale.com>", SoftwareApplication},
		{"linux", "google-chrome-stable", "Chrome Linux Team <chromium-dev@chromium.org>", SoftwareApplication},
		// ...except its libraries, headers and the shared halves of split packages.
		{"linux", "libcufile-dev-13-5", "cudatools <cudatools@nvidia.com>", SoftwareComponent},
		{"linux", "libnvidia-container1", "NVIDIA CORPORATION <cudatools@nvidia.com>", SoftwareComponent},
		{"linux", "vendor-tool-common", "Vendor <ops@vendor.example>", SoftwareComponent},
		{"linux", "vendor-tool-libs", "Vendor <ops@vendor.example>", SoftwareComponent},
		{"linux", "vendor-kernel-devel", "Vendor <ops@vendor.example>", SoftwareComponent},
		{"linux", "vendor-headers-6.8", "Vendor <ops@vendor.example>", SoftwareComponent},
		// "libre…" names applications, and "-dev" a release channel as often as
		// development files: neither is enough to hide what someone installed.
		{"linux", "libreoffice-core", "The Document Foundation", SoftwareApplication},
		{"linux", "librewolf", "LibreWolf Maintainers", SoftwareApplication},
		{"linux", "microsoft-edge-dev", "Microsoft Edge for Linux Team <edge-linux@microsoft.com>", SoftwareApplication},
		// A token is a whole word between hyphens, and a tail needs a head.
		{"linux", "data", "Vendor <ops@vendor.example>", SoftwareApplication},
		{"linux", "doctl", "Vendor <ops@vendor.example>", SoftwareApplication},

		// Windows: runtimes and redistributables an installer leaves behind.
		{"windows", "Microsoft Visual C++ 2013 Redistributable (x64) - 12.0.40664", "Microsoft Corporation", SoftwareComponent},
		{"windows", "Microsoft Visual C++ 2022 X64 Minimum Runtime - 14.50.35719", "Microsoft Corporation", SoftwareComponent},
		{"windows", "Microsoft .NET Runtime - 8.0.34 (x64)", "Microsoft Corporation", SoftwareComponent},
		{"windows", "Microsoft .NET Host FX Resolver - 6.0.36 (x64)", "Microsoft Corporation", SoftwareComponent},
		{"windows", "Microsoft ASP.NET Core 8.0.34 Shared Framework (x64)", "Microsoft Corporation", SoftwareComponent},
		{"windows", "Microsoft Windows Desktop Runtime - 6.0.36 (x64)", "Microsoft Corporation", SoftwareComponent},
		{"windows", "Microsoft Edge WebView2 Runtime", "Microsoft Corporation", SoftwareComponent},
		{"windows", "Security Update for Microsoft .NET Framework 4.5 (KB2737083)", "Microsoft Corporation", SoftwareComponent},
		{"windows", "Update for Windows 10 for x64-based Systems (KB5001716)", "Microsoft Corporation", SoftwareComponent},
		{"windows", "Realtek Audio Driver", "Realtek Semiconductor Corp.", SoftwareComponent},
		{"windows", "Windows Driver Package - Intel (e1dexpress) Net", "Intel", SoftwareComponent},
		// The same publisher's applications are not runtimes.
		{"windows", "Microsoft .NET SDK 8.0.404 (x64)", "Microsoft Corporation", SoftwareApplication},
		{"windows", "Microsoft Edge", "Microsoft Corporation", SoftwareApplication},
		{"windows", "Microsoft 365 Apps for business - en-us", "Microsoft Corporation", SoftwareApplication},
		{"windows", "Google Chrome", "Google LLC", SoftwareApplication},
		{"windows", "PowerShell 7-x64", "Microsoft Corporation", SoftwareApplication},
		// "Driver" as the product's own first word is the product.
		{"windows", "Driver Booster 11", "IObit", SoftwareApplication},
		{"windows", "DriverPack Cloud", "DriverPack", SoftwareApplication},

		// A rule belongs to its OS: a name that is plumbing on one platform is
		// not filed as plumbing on another on the strength of the name.
		{"windows", "libusb-win32", "libusb", SoftwareApplication},
		{"darwin", "Realtek Audio Driver", "Realtek Semiconductor Corp.", SoftwareApplication},
		{"linux", "Spotlight", "Software Signing", SoftwareApplication},
		// An OS without rules hides nothing.
		{"freebsd", "bash", "Ubuntu Developers", SoftwareApplication},
		{"", "Spotlight", "Software Signing", SoftwareApplication},
	}
	for _, tc := range tests {
		if got := softwareKind(tc.os, tc.name, tc.publisher); got != tc.want {
			t.Errorf("softwareKind(%q, %q, %q) = %s, want %s", tc.os, tc.name, tc.publisher, got, tc.want)
		}
	}
}

func TestCompareVersions(t *testing.T) {
	// Each list is in ascending order.
	for _, order := range [][]string{
		{"", "1", "1.0", "1.0.1", "1.2", "1.10", "2.0"},
		{"9.12", "10.2", "10.10", "100"},
		{"158.0.8127.108", "158.0.8127.109", "159.0.8154.58"},
		{"5.11.9 (10046)", "5.16.10 (25689)", "6.4.3 (52139)"},
		{"1.0-beta", "1.0-rc1", "1.0-rc2", "1.0-rc10"},
		{"16.0.5491.7", "16.0.18129.20158", "16.0.20625.20142"},
		{"V4.5L10", "v4.5L11"},
		{"1.x", "1.2"},
		{"007", "8"},
	} {
		for i := range order {
			for j := range order {
				got, want := compareVersions(order[i], order[j]), sign(i-j)
				if got != want {
					t.Errorf("compareVersions(%q, %q) = %d, want %d", order[i], order[j], got, want)
				}
			}
		}
	}
	// A total order even for strings that read alike, so a sort is stable
	// across runs.
	if compareVersions("1.01", "1.1") == 0 || compareVersions("1.01", "1.1") != -compareVersions("1.1", "1.01") {
		t.Error("versions that differ only in leading zeros must order consistently")
	}
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}

func TestBuildSoftwareCatalog(t *testing.T) {
	groups := []softwareGroup{
		// Chrome on both platforms, the Mac one already under the publisher the
		// query normalised it to.
		{OS: "darwin", Name: "Google Chrome", Publisher: "Google LLC", Total: true, Devices: 3},
		{OS: "darwin", Name: "Google Chrome", Publisher: "Google LLC", Version: "158.0.8127.108", Devices: 2},
		{OS: "darwin", Name: "Google Chrome", Publisher: "Google LLC", Version: "130.0.6723.92", Devices: 1},
		{OS: "windows", Name: "Google Chrome", Publisher: "Google LLC", Total: true, Devices: 2},
		{OS: "windows", Name: "Google Chrome", Publisher: "Google LLC", Version: "158.0.8127.108", Devices: 1},
		{OS: "windows", Name: "Google Chrome", Publisher: "Google LLC", Version: "159.0.8154.58", Devices: 1},
		// Two versions on one machine: one device, two version rows.
		{OS: "darwin", Name: "claude", Publisher: "Anthropic PBC", Total: true, Devices: 1},
		{OS: "darwin", Name: "claude", Publisher: "Anthropic PBC", Version: "2.1.284", Devices: 1},
		{OS: "darwin", Name: "claude", Publisher: "Anthropic PBC", Version: "2.1.337", Devices: 1},
		// A different product whose name differs only in case.
		{OS: "darwin", Name: "Claude", Publisher: "Anthropic PBC", Total: true, Devices: 1},
		{OS: "darwin", Name: "Claude", Publisher: "Anthropic PBC", Version: "18.57950.1", Devices: 1},
		// The same name from another publisher is another row.
		{OS: "darwin", Name: "Google Chrome", Publisher: "unknown", Total: true, Devices: 1},
		{OS: "darwin", Name: "Google Chrome", Publisher: "unknown", Version: "", Devices: 1},
		// Plumbing present on every Mac.
		{OS: "darwin", Name: "Spotlight", Publisher: "macOS Software Signing", Total: true, Devices: 3},
		{OS: "darwin", Name: "Spotlight", Publisher: "macOS Software Signing", Version: "3.0", Devices: 3},
	}
	got := buildSoftwareCatalog(groups)

	want := []SoftwareApp{
		{Name: "Google Chrome", Publisher: "Google LLC", Kind: SoftwareApplication, Devices: 5, OS: []string{"darwin", "windows"},
			Versions: []SoftwareVersion{{"159.0.8154.58", 1}, {"158.0.8127.108", 3}, {"130.0.6723.92", 1}}},
		{Name: "Spotlight", Publisher: "macOS Software Signing", Kind: SoftwareComponent, Devices: 3, OS: []string{"darwin"},
			Versions: []SoftwareVersion{{"3.0", 3}}},
		{Name: "Claude", Publisher: "Anthropic PBC", Kind: SoftwareApplication, Devices: 1, OS: []string{"darwin"},
			Versions: []SoftwareVersion{{"18.57950.1", 1}}},
		{Name: "claude", Publisher: "Anthropic PBC", Kind: SoftwareApplication, Devices: 1, OS: []string{"darwin"},
			Versions: []SoftwareVersion{{"2.1.337", 1}, {"2.1.284", 1}}},
		{Name: "Google Chrome", Publisher: "unknown", Kind: SoftwareApplication, Devices: 1, OS: []string{"darwin"},
			Versions: []SoftwareVersion{{"", 1}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("catalog =\n%+v\nwant\n%+v", got, want)
	}

	// The order is the product of the rows, not of the order they arrived in:
	// the query does not sort, and a map decides nothing here.
	reversed := append([]softwareGroup(nil), groups...)
	sort.SliceStable(reversed, func(i, j int) bool { return i > j })
	if again := buildSoftwareCatalog(reversed); !reflect.DeepEqual(again, want) {
		t.Fatalf("catalog depends on input order:\n%+v", again)
	}
}

// One name can be plumbing on one OS and a product on another. Joining them
// would put the plumbing in the application list, or hide the product.
func TestBuildSoftwareCatalogKeepsKindsApart(t *testing.T) {
	got := buildSoftwareCatalog([]softwareGroup{
		{OS: "windows", Name: "Vendor Driver", Publisher: "Vendor", Total: true, Devices: 2},
		{OS: "windows", Name: "Vendor Driver", Publisher: "Vendor", Version: "1.0", Devices: 2},
		{OS: "darwin", Name: "Vendor Driver", Publisher: "Vendor", Total: true, Devices: 1},
		{OS: "darwin", Name: "Vendor Driver", Publisher: "Vendor", Version: "1.0", Devices: 1},
	})
	if len(got) != 2 {
		t.Fatalf("want one row per kind, got %+v", got)
	}
	if got[0].Kind != SoftwareComponent || got[0].Devices != 2 || got[1].Kind != SoftwareApplication || got[1].Devices != 1 {
		t.Fatalf("kinds were merged: %+v", got)
	}
}

func TestSoftwareQueryFilter(t *testing.T) {
	apps := []SoftwareApp{
		{Name: "Google Chrome", Publisher: "Google LLC", Kind: SoftwareApplication,
			Versions: []SoftwareVersion{{"159.0", 1}, {"158.0", 3}}},
		{Name: "Zoom", Publisher: "Zoom Video Communications, Inc.", Kind: SoftwareApplication,
			Versions: []SoftwareVersion{{"6.4.3", 2}}},
		// Reported with a version by some machines and without by others: one
		// known version, so not drift.
		{Name: "Agent", Publisher: "Vendor", Kind: SoftwareApplication,
			Versions: []SoftwareVersion{{"2.0", 1}, {"", 4}}},
		{Name: "Google Update Helper", Publisher: "Google LLC", Kind: SoftwareComponent,
			Versions: []SoftwareVersion{{"1.3.36", 1}, {"1.3.35", 1}}},
	}
	names := func(q SoftwareQuery) []string {
		out := []string{}
		for _, app := range q.Filter(apps) {
			out = append(out, app.Name)
		}
		return out
	}
	for _, tc := range []struct {
		why  string
		q    SoftwareQuery
		want []string
	}{
		{"the zero value keeps everything, in order", SoftwareQuery{},
			[]string{"Google Chrome", "Zoom", "Agent", "Google Update Helper"}},
		{"kind", SoftwareQuery{Kind: SoftwareApplication}, []string{"Google Chrome", "Zoom", "Agent"}},
		{"kind", SoftwareQuery{Kind: SoftwareComponent}, []string{"Google Update Helper"}},
		{"match reads the name, whatever the case", SoftwareQuery{Match: " chrome "}, []string{"Google Chrome"}},
		{"match reads the publisher too", SoftwareQuery{Match: "google"}, []string{"Google Chrome", "Google Update Helper"}},
		{"an unknown version is not a second version", SoftwareQuery{MultipleVersions: true},
			[]string{"Google Chrome", "Google Update Helper"}},
		{"the conditions combine", SoftwareQuery{Kind: SoftwareApplication, Match: "google", MultipleVersions: true},
			[]string{"Google Chrome"}},
		{"nothing matches", SoftwareQuery{Match: "nginx"}, []string{}},
	} {
		if got := names(tc.q); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v kept %v, want %v", tc.why, tc.q, got, tc.want)
		}
	}
	// A miss is an empty list that encodes as [], never null.
	if got := (SoftwareQuery{Match: "nginx"}).Filter(apps); got == nil {
		t.Error("Filter returned nil for no matches")
	}

	if got := SoftwareKindCounts(apps); got[SoftwareApplication] != 3 || got[SoftwareComponent] != 1 {
		t.Errorf("counts = %v, want 3 applications and 1 component", got)
	}
	// Both keys are present when nothing was counted, so a reader can tell
	// "none" from "not counted".
	if got := SoftwareKindCounts(nil); len(got) != 2 {
		t.Errorf("counts of an empty catalog = %v, want both kinds at zero", got)
	}
}
