package main

import (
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

func TestParseTabbedSoftwareIncludesManufacturerAndHandle(t *testing.T) {
	rows := parseTabbed([]byte("alpha\t1.2.3\tExample Corp\nbeta\t4.5.6\n"), handleDpkg)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	want := map[string]string{"name": "alpha", "version": "1.2.3", "manufacturer": "Example Corp", "scope": "machine", "handle": "dpkg:alpha"}
	if !reflect.DeepEqual(rows[0], want) {
		t.Errorf("row = %v, want %v", rows[0], want)
	}
	if got := rows[1]["manufacturer"]; got != "" {
		t.Errorf("missing manufacturer = %q, want empty", got)
	}
}

func TestParseDarwinSoftwareIncludesSigningIdentityAndPath(t *testing.T) {
	rows := parseDarwinSoftware([]byte(`{"SPApplicationsDataType":[{"_name":"Example App","version":"7.0","path":"/Applications/Example App.app","signed_by":["Developer ID Application: Example Corp"]},{"_name":"System App","obtained_from":"apple"},{"_name":"Calculator","version":"11.0","path":"/System/Applications/Calculator.app","obtained_from":"apple"},{"_name":"Safari","version":"26.1","path":"/Applications/Safari.app","obtained_from":"apple"}]}`))
	if len(rows) != 4 {
		t.Fatalf("rows = %d, want 4", len(rows))
	}
	for i, want := range []string{"", "", "true", ""} {
		if got := rows[i][preinstalledKey]; got != want {
			t.Errorf("%s: preinstalled = %q, want %q (only the system volume's apps)", rows[i]["name"], got, want)
		}
	}
	if got := rows[0]["manufacturer"]; !strings.Contains(got, "Example Corp") {
		t.Errorf("manufacturer = %q, want signing identity", got)
	}
	if got := rows[0]["handle"]; got != "app:/Applications/Example App.app" {
		t.Errorf("handle = %q", got)
	}
	if got := rows[1]["manufacturer"]; got != "apple" {
		t.Errorf("fallback manufacturer = %q, want apple", got)
	}
	if got := rows[1]["handle"]; got != "" {
		t.Errorf("no path must give no handle, got %q", got)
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
	if scan.Items[1]["scope"] != "user:"+sidAlice || !strings.HasPrefix(scan.Items[1]["handle"], "reg:HKEY_USERS") {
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
	sw := sortSoftware([]map[string]string{
		softwareItem("Reader", "24.1", "Adobe", "user:"+sidAlice, "reg:HKEY_USERS\\a\\Reader"),
		softwareItem("Reader", "24.1", "Adobe", "machine", "reg:HKLM\\64\\Reader"),
		softwareItem("Reader", "19.0", "Adobe", "machine", "reg:HKLM\\32\\Reader"),
		softwareItem("Reader", "19.0", "Adobe", "machine", "reg:HKLM\\32\\Reader"),
		softwareItem("Reader", "19.0", "Adobe", "machine", "reg:HKLM\\64\\Reader19"),
		softwareItem("alpha", "1", "", "machine", ""),
		softwareItem("alpha", "1", "", "machine", ""),
		softwareItem("Teams", "25.1", "Microsoft", "user:"+sidAlice, "appx:MSTeams_25.1"),
		softwareItem("Teams", "25.1", "Microsoft", "user:"+sidBob, "appx:MSTeams_25.1"),
	})
	var got []string
	for _, s := range sw {
		got = append(got, s["name"]+" "+s["version"]+" "+s["scope"])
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
	want := []string{"true", "", "", ""}
	for i, it := range scan.Items {
		if it[preinstalledKey] != want[i] {
			t.Errorf("%s: preinstalled = %q, want %q", it["name"], it[preinstalledKey], want[i])
		}
		if _, ok := it[preinstalledKey]; ok && want[i] == "" {
			t.Errorf("%s: an unmarked entry must not carry the key", it["name"])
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
		t.Fatal("windowsSoftwarePS collapses entries; dedupe happens in sortSoftware, by handle")
	}
}

func TestCapSoftware(t *testing.T) {
	var sw []map[string]string
	for i := 0; i < maxSoftware+5; i++ {
		sw = append(sw, softwareItem(fmt.Sprintf("pkg%05d", i), "1", "", "machine", ""))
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
	bobApp := softwareItem("Slack", "4.41", "Slack", "user:"+sidBob, "reg:HKEY_USERS\\"+sidBob+"\\Software\\Microsoft\\Windows\\CurrentVersion\\Uninstall\\slack")
	gone := "S-1-5-21-9-9-9-1005"
	cache := userSoftwareCache{
		sidBob: {bobApp},
		gone:   {softwareItem("Old", "1", "", "user:"+gone, "reg:HKEY_USERS\\"+gone+"\\x")},
	}
	items, next := mergeUserSoftware(scan, cache)

	names := map[string]bool{}
	for _, it := range items {
		names[it["name"]+"|"+it["scope"]] = true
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
	if len(next[sidAlice]) != 1 || next[sidAlice][0]["name"] != "Zoom Workplace" {
		t.Errorf("the signed-in user's list must be refreshed: %v", next[sidAlice])
	}
	if len(next[sidBob]) != 1 {
		t.Errorf("Bob's cache = %v; Store apps are read for every user and must not be cached", next[sidBob])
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
	app := softwareItem("Slack", "4.41", "Slack", "user:"+sidBob, "reg:HKEY_USERS\\x")
	saveUserSoftwareCache(path, userSoftwareCache{sidBob: {app}})
	if got := loadUserSoftwareCache(path); !reflect.DeepEqual(got, userSoftwareCache{sidBob: {app}}) {
		t.Fatalf("round trip = %v", got)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("cache must be private to the agent: %v %v", info, err)
	}
	tampered := `{"` + sidBob + `":[{"name":"Slack","scope":"user:` + sidAlice + `","handle":"reg:k"},{"name":"X","scope":"user:` + sidBob + `","handle":"appx:x"}],"S-1-5-18":[{"name":"Y","scope":"user:S-1-5-18","handle":"reg:k"}]}`
	if err := os.WriteFile(path, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}
	got := loadUserSoftwareCache(path)
	if len(got) != 1 || len(got[sidBob]) != 0 {
		t.Fatalf("entries for another user, a non-registry handle or a service account must be dropped: %v", got)
	}
	if loadUserSoftwareCache("") != nil || loadUserSoftwareCache(filepath.Join(t.TempDir(), "none")) != nil {
		t.Fatal("no path or no file means no cache")
	}
}

func TestAddSoftwareMarksIncompleteLists(t *testing.T) {
	one := []map[string]string{softwareItem("a", "1", "", "machine", "dpkg:a")}
	for name, tc := range map[string]struct {
		in   softwareInventory
		want map[string]any
	}{
		"failed":    {softwareInventory{}, map[string]any{"software": []map[string]string(nil)}},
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
