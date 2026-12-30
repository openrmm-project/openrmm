package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const (
	sidAlice = "S-1-5-21-1111111111-2222222222-3333333333-1001"
	sidBob   = "S-1-12-1-1234567890-1234567890-1234567890-1234567890"
)

// What dpkg-query prints for dpkgFormat, from a Debian container, plus a package
// removed with its configuration left behind, one dpkg only knows of, and one on
// hold. libssl3 is why the source package matters: advisories name openssl.
func TestParseDpkg(t *testing.T) {
	rows := parseDpkg([]byte("ii \tlibssl3\t3.0.15-1~deb12u1\topenssl\t3.0.15-1~deb12u1\tDebian OpenSSL Team <pkg-openssl-devel@alioth-lists.debian.net>\n" +
		"ii \tbsdutils\t1:2.38.1-5+deb12u3\tutil-linux\t2.38.1-5+deb12u3\tutil-linux packagers <util-linux@packages.debian.org>\n" +
		"rc \told-kernel\t6.1.0-10\tlinux\t6.1.38-1\tDebian Kernel Team\n" +
		"un \tnever-installed\t\t\t\t\n" +
		"hi \theld\t1.0\theld\t1.0\n\n"))
	want := []softwareEntry{
		{Name: "libssl3", Version: "3.0.15-1~deb12u1", Manufacturer: "Debian OpenSSL Team <pkg-openssl-devel@alioth-lists.debian.net>", Scope: "machine", SourcePackage: "openssl", SourceVersion: "3.0.15-1~deb12u1", key: "dpkg:libssl3"},
		{Name: "bsdutils", Version: "1:2.38.1-5+deb12u3", Manufacturer: "util-linux packagers <util-linux@packages.debian.org>", Scope: "machine", SourcePackage: "util-linux", SourceVersion: "2.38.1-5+deb12u3", key: "dpkg:bsdutils"},
		{Name: "held", Version: "1.0", Scope: "machine", SourcePackage: "held", SourceVersion: "1.0", key: "dpkg:held"},
	}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("rows = %+v\nwant %+v", rows, want)
	}
}

// What rpm prints for rpmFormat: the epoch and release are part of the version
// a fix is compared with, and a public key has no source RPM.
func TestParseRpm(t *testing.T) {
	rows := parseRpm([]byte("openssl-libs\t1:3.2.2-6.el9_5\topenssl-3.2.2-6.el9_5.src.rpm\tx86_64\tRocky Enterprise Software Foundation\n" +
		"openssl-libs\t1:3.2.2-6.el9_5\topenssl-3.2.2-6.el9_5.src.rpm\ti686\tRocky Enterprise Software Foundation\n" +
		"gpg-pubkey\t0:350d275d-6279464b\t(none)\t(none)\t(none)\n"))
	want := []softwareEntry{
		{Name: "openssl-libs", Version: "1:3.2.2-6.el9_5", Manufacturer: "Rocky Enterprise Software Foundation", Scope: "machine", SourceRPM: "openssl-3.2.2-6.el9_5.src.rpm", Arch: "x86_64", key: "rpm:openssl-libs.x86_64"},
		{Name: "openssl-libs", Version: "1:3.2.2-6.el9_5", Manufacturer: "Rocky Enterprise Software Foundation", Scope: "machine", SourceRPM: "openssl-3.2.2-6.el9_5.src.rpm", Arch: "i686", key: "rpm:openssl-libs.i686"},
		{Name: "gpg-pubkey", Version: "0:350d275d-6279464b", Scope: "machine", key: "rpm:gpg-pubkey."},
	}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("rows = %+v\nwant %+v", rows, want)
	}
	if got := sortSoftware(rows); len(got) != 3 {
		t.Fatalf("sorted = %+v; the 32-bit copy is an install of its own", got)
	}
}

func TestOSRelease(t *testing.T) {
	const debian = "PRETTY_NAME=\"Debian GNU/Linux 12 (bookworm)\"\nNAME=\"Debian GNU/Linux\"\nVERSION_ID=\"12\"\nVERSION_CODENAME=bookworm\nID=debian\nHOME_URL=\"https://www.debian.org/\"\n"
	want := map[string]string{"id": "debian", "version_id": "12", "version_codename": "bookworm", "pretty_name": "Debian GNU/Linux 12 (bookworm)"}
	for _, path := range []string{"/etc/os-release", "/usr/lib/os-release"} {
		got := osRelease(func(p string) ([]byte, error) {
			if p == path {
				return []byte(debian), nil
			}
			return nil, os.ErrNotExist
		})
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v", path, got, want)
		}
	}
	if got := osRelease(func(string) ([]byte, error) { return nil, os.ErrNotExist }); got != nil {
		t.Errorf("no file: %v, want nothing reported", got)
	}
}

// The key is how the agent tells installs apart. Nothing off the device needs a
// registry path or a package id, so it must never leave in a snapshot or in the
// answer to a device query, which is the same type.
func TestSoftwareEntryReportsNoKey(t *testing.T) {
	raw, err := json.Marshal(newSoftware("7-Zip", "23.01", "Igor Pavlov", "machine", `reg:HKEY_LOCAL_MACHINE\x`))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(raw), `{"name":"7-Zip","version":"23.01","manufacturer":"Igor Pavlov","scope":"machine"}`; got != want {
		t.Fatalf("entry = %s, want %s", got, want)
	}
	raw, _ = json.Marshal(softwareEntry{Name: "Calculator", Preinstalled: true})
	if !strings.Contains(string(raw), `"preinstalled":"true"`) {
		t.Fatalf("entry = %s; preinstalled is the text the server and console compare with", raw)
	}
}

func TestParseDarwinSoftwareIncludesSigningIdentityAndPath(t *testing.T) {
	rows := parseDarwinSoftware([]byte(`{"SPApplicationsDataType":[{"_name":"Example App","version":"7.0","path":"/Applications/Example App.app","signed_by":["Developer ID Application: Example Corp"]},{"_name":"System App","obtained_from":"apple"},{"_name":"Calculator","version":"11.0","path":"/System/Applications/Calculator.app","obtained_from":"apple"},{"_name":"Safari","version":"26.1","path":"/Applications/Safari.app","obtained_from":"apple"}]}`))
	if len(rows) != 4 {
		t.Fatalf("rows = %d, want 4", len(rows))
	}
	for i, want := range []bool{false, false, true, false} {
		if got := rows[i].Preinstalled; got != want {
			t.Errorf("%s: preinstalled = %v, want %v (only the system volume's apps)", rows[i].Name, got, want)
		}
	}
	if got := rows[0].Manufacturer; !strings.Contains(got, "Example Corp") {
		t.Errorf("manufacturer = %q, want signing identity", got)
	}
	if got := rows[0].key; got != "app:/Applications/Example App.app" {
		t.Errorf("key = %q", got)
	}
	if got := rows[1].Manufacturer; got != "apple" {
		t.Errorf("fallback manufacturer = %q, want apple", got)
	}
	if got := rows[1].key; got != "" {
		t.Errorf("no path must give no key, got %q", got)
	}
}

// What windowsSoftwarePS prints, as PowerShell 5.1 writes it.
const windowsScanFixture = `{"loaded":"` + sidAlice + `","profiles":["` + sidAlice + `","` + sidBob + `","S-1-5-18"],"items":[
{"n":"7-Zip 23.01 (x64)","v":"23.01","p":"Igor Pavlov","s":"machine","h":"reg:HKEY_LOCAL_MACHINE\\SOFTWARE\\Microsoft\\Windows\\CurrentVersion\\Uninstall\\7-Zip"},
{"n":"Zoom Workplace","v":"6.2.0","p":"Zoom","s":"user:` + sidAlice + `","h":"reg:HKEY_USERS\\` + sidAlice + `\\Software\\Microsoft\\Windows\\CurrentVersion\\Uninstall\\ZoomUMX"},
{"n":"Microsoft.PowerShell","v":"7.7.1.0","p":"Microsoft Corporation","s":"user:` + sidBob + `","h":"appx:Microsoft.PowerShell_7.7.1.0_x64__8wekyb3d8bbwe"},
{"n":"","v":"1","p":"","s":"machine","h":"reg:x"},
{"n":"Odd scope","v":"1","p":"","s":"user:S-1-5-18","h":"reg:y"}]}`

func TestParseWindowsSoftwareScan(t *testing.T) {
	scan, err := parseWindowsSoftwareScan([]byte(windowsScanFixture))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(scan.Loaded, []string{sidAlice}) {
		t.Errorf("loaded = %v (a single SID arrives as a string)", scan.Loaded)
	}
	if !reflect.DeepEqual(scan.Profiles, []string{sidAlice, sidBob}) {
		t.Errorf("profiles = %v (service accounts are not users)", scan.Profiles)
	}
	if len(scan.Items) != 3 {
		t.Fatalf("items = %v; an entry without a name or with a non-user scope must be dropped", scan.Items)
	}
	if scan.Items[1].Scope != "user:"+sidAlice || !strings.HasPrefix(scan.Items[1].key, "reg:HKEY_USERS") {
		t.Errorf("per-user item = %v", scan.Items[1])
	}
}

// The script's output under PowerShell against simulated registry and Store
// data: a Store app installed for two users must come through as two entries.
func TestParseWindowsSoftwareScanKeepsAStoreAppPerUser(t *testing.T) {
	out := `{"loaded":["S-1-5-21-1-2-3-1001"],"profiles":["S-1-5-21-1-2-3-1001","S-1-12-1-9-9-9-9"],"items":[{"n":"Microsoft.PowerShell","v":"7.7.1.0","p":"Microsoft Corporation","s":"user:S-1-5-21-1-2-3-1001","h":"appx:Microsoft.PowerShell_7.7.1.0_x64__8wekyb3d8bbwe"},{"n":"Microsoft.PowerShell","v":"7.7.1.0","p":"Microsoft Corporation","s":"user:S-1-12-1-9-9-9-9","h":"appx:Microsoft.PowerShell_7.7.1.0_x64__8wekyb3d8bbwe"}]}`
	scan, err := parseWindowsSoftwareScan([]byte(out))
	if err != nil {
		t.Fatal(err)
	}
	if got := sortSoftware(scan.Items); len(got) != 2 {
		t.Fatalf("items = %v, want one per user", got)
	}
}

func TestParseWindowsSoftwareScanAcceptsOneItemAndNoUsers(t *testing.T) {
	scan, err := parseWindowsSoftwareScan([]byte(`{"loaded":[],"profiles":null,"items":{"n":"App","v":"1","p":"P","s":"machine","h":"reg:k"}}`))
	if err != nil || len(scan.Items) != 1 || len(scan.Loaded) != 0 || len(scan.Profiles) != 0 {
		t.Fatalf("scan = %+v, err = %v", scan, err)
	}
	if _, err := parseWindowsSoftwareScan([]byte(`not json`)); err == nil {
		t.Fatal("invalid output must be an error, so the inventory reports no list rather than an empty one")
	}
}

// Sort-Object DisplayName -Unique used to keep one entry per display name, so
// an old copy beside a new one disappeared. Only exact repeats may go.
func TestSortSoftwareKeepsSameNamedInstalls(t *testing.T) {
	sw := sortSoftware([]softwareEntry{
		newSoftware("Reader", "24.1", "Adobe", "user:"+sidAlice, "reg:HKEY_USERS\\a\\Reader"),
		newSoftware("Reader", "24.1", "Adobe", "machine", "reg:HKLM\\64\\Reader"),
		newSoftware("Reader", "19.0", "Adobe", "machine", "reg:HKLM\\32\\Reader"),
		newSoftware("Reader", "19.0", "Adobe", "machine", "reg:HKLM\\32\\Reader"),
		newSoftware("Reader", "19.0", "Adobe", "machine", "reg:HKLM\\64\\Reader19"),
		newSoftware("alpha", "1", "", "machine", ""),
		newSoftware("alpha", "1", "", "machine", ""),
		newSoftware("Teams", "25.1", "Microsoft", "user:"+sidAlice, "appx:MSTeams_25.1"),
		newSoftware("Teams", "25.1", "Microsoft", "user:"+sidBob, "appx:MSTeams_25.1"),
	})
	var got []string
	for _, s := range sw {
		got = append(got, s.Name+" "+s.Version+" "+s.Scope)
	}
	want := []string{"alpha 1 machine", "Reader 19.0 machine", "Reader 19.0 machine", "Reader 24.1 machine", "Reader 24.1 user:" + sidAlice,
		"Teams 25.1 user:" + sidBob, "Teams 25.1 user:" + sidAlice} // scopes sort as text
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sorted = %q, want %q", got, want)
	}
}

// The collector must not collapse entries itself either.
// Windows' own Store apps are reported, marked as preinstalled; an app someone
// installed is not, and only a Store package can carry the mark.
func TestParseWindowsSoftwareScanMarksProvisionedStoreApps(t *testing.T) {
	out := `{"loaded":[],"profiles":[],"items":[
{"n":"Microsoft.WindowsCalculator","v":"11.2502.2.0","p":"Microsoft Corporation","s":"machine","h":"appx:Microsoft.WindowsCalculator_11.2502.2.0_x64__8wekyb3d8bbwe","b":true},
{"n":"Microsoft.PowerShell","v":"7.7.1.0","p":"Microsoft Corporation","s":"machine","h":"appx:Microsoft.PowerShell_7.7.1.0_x64__8wekyb3d8bbwe","b":false},
{"n":"7-Zip","v":"23.01","p":"Igor Pavlov","s":"machine","h":"reg:HKEY_LOCAL_MACHINE\\x","b":true},
{"n":"Old agent shape","v":"1","p":"","s":"machine","h":"appx:Old_1.0.0.0_x64__abc"}]}`
	scan, err := parseWindowsSoftwareScan([]byte(out))
	if err != nil {
		t.Fatal(err)
	}
	want := []bool{true, false, false, false}
	for i, it := range scan.Items {
		if it.Preinstalled != want[i] {
			t.Errorf("%s: preinstalled = %v, want %v", it.Name, it.Preinstalled, want[i])
		}
	}
}

func TestWindowsSoftwareScriptReadsProvisionedApps(t *testing.T) {
	for _, want := range []string{`AppxAllUserStore\Applications`, "PackageFamilyName", "b = $b"} {
		if !strings.Contains(windowsSoftwarePS, want) {
			t.Errorf("windowsSoftwarePS does not contain %q", want)
		}
	}
}

func TestWindowsSoftwareScriptKeepsDuplicates(t *testing.T) {
	if strings.Contains(windowsSoftwarePS, "-Unique") {
		t.Fatal("windowsSoftwarePS collapses entries; dedupe happens in sortSoftware, by key")
	}
}

func TestCapSoftware(t *testing.T) {
	var sw []softwareEntry
	for i := 0; i < maxSoftware+5; i++ {
		sw = append(sw, newSoftware(fmt.Sprintf("pkg%05d", i), "1", "", "machine", ""))
	}
	if got := capSoftware(sw); len(got) != maxSoftware {
		t.Fatalf("len = %d, want %d", len(got), maxSoftware)
	}
	if got := capSoftware(sw[:10]); len(got) != 10 {
		t.Fatalf("a short list must be kept whole, got %d", len(got))
	}
}

func TestMergeUserSoftwareKeepsSignedOutUsers(t *testing.T) {
	scan, err := parseWindowsSoftwareScan([]byte(windowsScanFixture))
	if err != nil {
		t.Fatal(err)
	}
	bobApp := newSoftware("Slack", "4.41", "Slack", "user:"+sidBob, "reg:HKEY_USERS\\"+sidBob+"\\Software\\Microsoft\\Windows\\CurrentVersion\\Uninstall\\slack")
	gone := "S-1-5-21-9-9-9-1005"
	cache := userSoftwareCache{
		sidBob: {bobApp},
		gone:   {newSoftware("Old", "1", "", "user:"+gone, "reg:HKEY_USERS\\"+gone+"\\x")},
	}
	items, next := mergeUserSoftware(scan, cache)

	names := map[string]bool{}
	for _, it := range items {
		names[it.Name+"|"+it.Scope] = true
	}
	if !names["Slack|user:"+sidBob] {
		t.Error("a signed-out user's apps must still be reported")
	}
	if names["Old|user:"+gone] {
		t.Error("a deleted profile's apps must not be reported")
	}
	if _, ok := next[gone]; ok {
		t.Error("a deleted profile must leave the cache")
	}
	if len(next[sidAlice]) != 1 || next[sidAlice][0].Name != "Zoom Workplace" {
		t.Errorf("the signed-in user's list must be refreshed: %v", next[sidAlice])
	}
	if len(next[sidBob]) != 1 {
		t.Errorf("Bob's cache = %v; Store apps are read for every user and must not be cached", next[sidBob])
	}

	// Signing out must not change the list: two installs with one name and
	// version stay two when they are read back from the cache.
	twins := []softwareEntry{newSoftware("Tool", "1", "", "user:"+sidBob, "reg:a"), newSoftware("Tool", "1", "", "user:"+sidBob, "reg:b")}
	path := filepath.Join(t.TempDir(), "cache")
	saveUserSoftwareCache(path, userSoftwareCache{sidBob: twins})
	signedOut, _ := mergeUserSoftware(&windowsSoftwareScan{Profiles: []string{sidBob}}, loadUserSoftwareCache(path))
	if got := sortSoftware(signedOut); len(got) != 2 {
		t.Errorf("after sign-out = %v, want both installs", got)
	}

	// Without a profile list the scan could not tell who was deleted: keep all.
	scan.Profiles = nil
	_, next = mergeUserSoftware(scan, cache)
	if _, ok := next[gone]; !ok {
		t.Error("an unreadable profile list must not empty the cache")
	}
}

func TestUserSoftwareCacheRoundTripRefusesForeignEntries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent-state.json.user-software")
	app := newSoftware("Slack", "4.41", "Slack", "user:"+sidBob, "reg:HKEY_USERS\\x")
	saveUserSoftwareCache(path, userSoftwareCache{sidBob: {app}})
	if got := loadUserSoftwareCache(path); !reflect.DeepEqual(got, userSoftwareCache{sidBob: {app}}) {
		t.Fatalf("round trip = %v", got)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("cache must be private to the agent: %v %v", info, err)
	}
	tampered := `{"` + sidBob + `":[{"name":"Slack","scope":"user:` + sidAlice + `","key":"reg:k"},{"name":"X","scope":"user:` + sidBob + `","key":"appx:x"}],"S-1-5-18":[{"name":"Y","scope":"user:S-1-5-18","key":"reg:k"}]}`
	if err := os.WriteFile(path, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}
	got := loadUserSoftwareCache(path)
	if len(got) != 1 || len(got[sidBob]) != 0 {
		t.Fatalf("entries for another user, a non-registry key or a service account must be dropped: %v", got)
	}
	if loadUserSoftwareCache("") != nil || loadUserSoftwareCache(filepath.Join(t.TempDir(), "none")) != nil {
		t.Fatal("no path or no file means no cache")
	}
}

func TestAddSoftwareMarksIncompleteLists(t *testing.T) {
	one := []softwareEntry{newSoftware("a", "1", "", "machine", "dpkg:a")}
	for name, tc := range map[string]struct {
		in   softwareInventory
		want map[string]any
	}{
		"failed":    {softwareInventory{}, map[string]any{"software": []softwareEntry(nil)}},
		"complete":  {softwareInventory{Items: one, Total: 1}, map[string]any{"software": one, "software_total": 1, "software_truncated": false}},
		"truncated": {softwareInventory{Items: one, Total: 5}, map[string]any{"software": one, "software_total": 5, "software_truncated": true}},
		"partial":   {softwareInventory{Items: one, Total: 1, Partial: true}, map[string]any{"software": one, "software_total": 1, "software_truncated": false, "software_partial": true}},
	} {
		data := map[string]any{}
		addSoftware(data, tc.in)
		if !reflect.DeepEqual(data, tc.want) {
			t.Errorf("%s: %v, want %v", name, data, tc.want)
		}
	}
}
