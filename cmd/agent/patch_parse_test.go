package main

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/p1ngu/rmm/internal/protocol"
)

func TestParseAptUpgradeReadsInstLinesAndSecurityOrigin(t *testing.T) {
	out := `NOTE: This is only a simulation!
Reading package lists...
Inst openssl [3.0.2-0ubuntu1.10] (3.0.2-0ubuntu1.12 Ubuntu:22.04/jammy-security [amd64])
Inst curl [7.81.0-1ubuntu1.13] (7.81.0-1ubuntu1.14 Ubuntu:22.04/jammy-updates [amd64])
Conf openssl (3.0.2-0ubuntu1.12 Ubuntu:22.04/jammy-security [amd64])
Inst
`
	items := parseAptUpgrade(out)
	if len(items) != 2 {
		t.Fatalf("items = %+v", items)
	}
	if items[0].Identifier != "openssl" || items[0].Version != "3.0.2-0ubuntu1.12" || items[0].Classification != protocol.PatchSecurity {
		t.Fatalf("openssl = %+v", items[0])
	}
	if items[1].Identifier != "curl" || items[1].Classification != protocol.PatchOther || items[1].Title != "curl 7.81.0-1ubuntu1.14" {
		t.Fatalf("curl = %+v", items[1])
	}
	if got := parseAptUpgrade(""); len(got) != 0 {
		t.Fatalf("nothing to upgrade: %+v", got)
	}
}

func TestParseDnfUpdateinfoClassifiesAdvisories(t *testing.T) {
	out := `RHSA-2026:1234 Important/Sec. openssl-1:3.0.7-27.el9.x86_64
RHBA-2026:0042 bugfix       tzdata-2026a-1.el9.noarch
too short
`
	items := parseDnfUpdateinfo(out)
	if len(items) != 2 {
		t.Fatalf("items = %+v", items)
	}
	if items[0].Identifier != "openssl-1:3.0.7-27.el9.x86_64" || items[0].Classification != protocol.PatchImportant ||
		items[0].Title != "openssl-1:3.0.7-27.el9.x86_64 (RHSA-2026:1234)" {
		t.Fatalf("openssl = %+v", items[0])
	}
	if items[1].Classification != protocol.PatchOptional {
		t.Fatalf("bugfix = %+v", items[1])
	}
}

func TestClassifyDnf(t *testing.T) {
	for typ, want := range map[string]string{
		"Critical/Sec.":  protocol.PatchCritical,
		"Important/Sec.": protocol.PatchImportant,
		"Moderate/Sec.":  protocol.PatchModerate,
		"Low/Sec.":       protocol.PatchSecurity,
		"bugfix":         protocol.PatchOptional,
		"enhancement":    protocol.PatchOther,
	} {
		if got := classifyDnf(typ); got != want {
			t.Errorf("classifyDnf(%q) = %q, want %q", typ, got, want)
		}
	}
}

func TestParseSoftwareUpdateListReadsLabelsAndRestarts(t *testing.T) {
	out := `Software Update Tool

Finding available software
Software Update found the following new or updated software:
* Label: macOS Sonoma 14.7.1-23H222
	Title: macOS Sonoma 14.7.1, Version: 14.7.1, Size: 1612000KiB, Recommended: YES, Action: restart,
* Label: Safari18.1SonomaAuto-18.1
	Title: Safari, Version: 18.1, Size: 160000KiB, Recommended: YES,
* Label: Security Response 1
	Title: Background Security Improvement, Version: 1, Size: 10KiB,`
	items := parseSoftwareUpdateList(out)
	if len(items) != 3 {
		t.Fatalf("items = %+v", items)
	}
	if items[0].Identifier != "macOS Sonoma 14.7.1-23H222" || !items[0].RebootRequired ||
		items[0].Title != "macOS Sonoma 14.7.1" || items[0].Version != "14.7.1" {
		t.Fatalf("macOS = %+v", items[0])
	}
	if items[1].RebootRequired || items[1].Classification != protocol.PatchOther || items[1].Title != "Safari 18.1" {
		t.Fatalf("Safari = %+v", items[1])
	}
	if items[2].Classification != protocol.PatchSecurity {
		t.Fatalf("security title = %+v", items[2])
	}
}

// The identifiers reach apt-get, dnf and softwareupdate as arguments, and a
// PowerShell script on Windows: none may become an option or a fragment.
func TestValidPatchIdentifier(t *testing.T) {
	cases := []struct {
		goos, id string
		want     bool
	}{
		{"windows", "KB5034441", true},
		{"windows", "0a1b2c3d-4e5f-6789-abcd-ef0123456789", true},
		{"windows", "KB123'; Remove-Item C:\\ -Recurse; '", false},
		{"windows", "", false},
		{"linux", "openssl", true},
		{"linux", "libstdc++6", true},
		{"linux", "openssl-1:3.0.7-27.el9.x86_64", true},
		{"linux", "-oAPT::Update::Pre-Invoke::=touch /tmp/x", false},
		{"linux", "pkg name", false},
		{"linux", "", false},
		{"darwin", "macOS Sonoma 14.7.1-23H222", true},
		{"darwin", "-a", false},
		{"darwin", "label\nwith newline", false},
		{"darwin", strings.Repeat("x", 257), false},
	}
	for _, c := range cases {
		if got := validPatchIdentifier(c.goos, c.id); got != c.want {
			t.Errorf("validPatchIdentifier(%s, %q) = %v, want %v", c.goos, c.id, got, c.want)
		}
	}
}

func TestSplitPatchIdentifiersRefusesMalformedOnes(t *testing.T) {
	ids, refused := splitPatchIdentifiers("linux", []string{"curl", "--allow-downgrades", "openssl"})
	if strings.Join(ids, ",") != "curl,openssl" {
		t.Fatalf("ids = %v", ids)
	}
	if len(refused) != 1 || refused[0].Identifier != "--allow-downgrades" || refused[0].Success || refused[0].Error == "" {
		t.Fatalf("refused = %+v", refused)
	}
}

// With nothing well-formed left, no package manager runs at all: an empty list
// would mean "install everything" to apt-get and softwareupdate.
func TestInstallPatchesNeverRunsWithOnlyRefusedIdentifiers(t *testing.T) {
	results, reboot := installPatches([]string{"-a", "--help", "x\ny"})
	if reboot || len(results) != 3 {
		t.Fatalf("results = %+v, reboot %v", results, reboot)
	}
	for _, r := range results {
		if r.Success || !strings.Contains(r.Error, "refused") {
			t.Fatalf("result = %+v", r)
		}
	}
	if res, reboot := installPatches(nil); res != nil || reboot {
		t.Fatalf("empty install = %+v %v", res, reboot)
	}
}

func TestUniformResultAndErrOut(t *testing.T) {
	res, reboot := uniformResult([]string{"a", "b"}, true, true, "")
	if len(res) != 2 || !res[0].Success || !res[1].RebootRequired || !reboot {
		t.Fatalf("success = %+v %v", res, reboot)
	}
	res, reboot = uniformResult([]string{"a"}, false, true, "boom")
	if res[0].Success || res[0].Error != "boom" || reboot {
		t.Fatalf("failure = %+v %v", res, reboot)
	}
	if errOut(nil, []byte("ignored")) != "" {
		t.Fatal("no error, no message")
	}
	if got := errOut(errors.New("exit 1"), nil); got != "exit 1" {
		t.Fatalf("empty output = %q", got)
	}
	long := strings.Repeat("a", 900) + "THE END"
	if got := errOut(errors.New("x"), []byte(long)); len(got) != 800 || !strings.HasSuffix(got, "THE END") {
		t.Fatalf("long output keeps its last 800 bytes: %d", len(got))
	}
}

func TestHandlePatchInstallWithoutIdentifiersSendsNothing(t *testing.T) {
	a := &agent{send: make(chan []byte, 1)}
	a.handlePatchInstall(protocol.PatchInstallMsg{RequestID: "r1"})
	select {
	case frame := <-a.send:
		t.Fatalf("queued %s", frame)
	default:
	}
}

func TestParseWindowsPatchOutputReadsCVEs(t *testing.T) {
	out := `[{"identifier":"KB5030211","title":"2026-11 Cumulative Update","severity":"Critical","categories":"Security Updates","kb":"KB5030211","cves":"CVE-2026-1001,cve-2026-1002,,CVE-2026-1001,not-a-cve","reboot":true},
{"identifier":"KB890830","title":"Malicious Software Removal Tool","severity":"","categories":"Update Rollups","kb":"KB890830","cves":"","reboot":false}]`
	items, err := parseWindowsPatchOutput(out)
	if err != nil || len(items) != 2 {
		t.Fatalf("items = %+v, err = %v", items, err)
	}
	if want := []string{"CVE-2026-1001", "CVE-2026-1002"}; !reflect.DeepEqual(items[0].CVEs, want) {
		t.Fatalf("cves = %v, want %v", items[0].CVEs, want)
	}
	if items[1].CVEs != nil {
		t.Fatalf("an update without CVEs must report none, got %v", items[1].CVEs)
	}
}

// The scan script must ask Windows Update for the CVE ids, or nothing fills them.
func TestWUAScanAsksForCVEs(t *testing.T) {
	if !strings.Contains(wuaScanPS, "$u.CveIDs") || !strings.Contains(wuaScanPS, "cves ") {
		t.Fatal("wuaScanPS no longer emits CveIDs")
	}
}

func TestParseDnfCVEsAttachesThemPerPackage(t *testing.T) {
	advisories := parseDnfUpdateinfo(`RHSA-2026:1234 Important/Sec. openssl-1:3.0.7-27.el9.x86_64
RHSA-2026:1240 Moderate/Sec.  curl-7.76.1-31.el9.x86_64
RHBA-2026:0042 bugfix         tzdata-2026a-1.el9.noarch
`)
	byPkg := parseDnfCVEs(`CVE-2026-1111 Important/Sec. openssl-1:3.0.7-27.el9.x86_64
CVE-2026-1112 Important/Sec. openssl-1:3.0.7-27.el9.x86_64
CVE-2026-2222 Moderate/Sec.  curl-7.76.1-31.el9.x86_64
RHBA-2026:0042 bugfix        tzdata-2026a-1.el9.noarch
short line
`)
	attachDnfCVEs(advisories, byPkg)
	want := map[string][]string{
		"openssl-1:3.0.7-27.el9.x86_64": {"CVE-2026-1111", "CVE-2026-1112"},
		"curl-7.76.1-31.el9.x86_64":     {"CVE-2026-2222"},
		"tzdata-2026a-1.el9.noarch":     nil,
	}
	for _, it := range advisories {
		if !reflect.DeepEqual(it.CVEs, want[it.Identifier]) {
			t.Errorf("%s cves = %v, want %v", it.Identifier, it.CVEs, want[it.Identifier])
		}
	}
}

// The testdata files are real `dnf -q updateinfo list --available` output, without
// and with --with-cve, from a Rocky Linux 9.9 container (dnf 4.14) in December
// 2026. Besides CVE ids, --with-cve lists every other reference of an advisory
// in the same column (RHSA/RLSA ids, even a "CC-BY-4.0" license tag); none of
// those may become a CVE.
func TestDnfParsersReadRealRocky9Output(t *testing.T) {
	list, err := os.ReadFile("testdata/dnf-updateinfo-rocky9.txt")
	if err != nil {
		t.Fatal(err)
	}
	withCVE, err := os.ReadFile("testdata/dnf-updateinfo-cve-rocky9.txt")
	if err != nil {
		t.Fatal(err)
	}
	items := parseDnfUpdateinfo(string(list))
	if len(items) != 21 {
		t.Fatalf("advisory lines = %d, want 21", len(items))
	}
	byPkg := parseDnfCVEs(string(withCVE))
	total := 0
	for pkg, ids := range byPkg {
		for _, id := range ids {
			if !protocol.IsCVE(id) {
				t.Errorf("%s: %q taken as a CVE", pkg, id)
			}
		}
		total += len(ids)
	}
	if len(byPkg) != 20 || total != 77 {
		t.Fatalf("packages with CVEs = %d, CVE lines = %d; want 20 and 77", len(byPkg), total)
	}
	attachDnfCVEs(items, byPkg)
	got := map[string]protocol.PatchItem{}
	for _, it := range items {
		got[it.Identifier] = it
	}
	curl := got["curl-minimal-7.76.1-44.el9_9.1.aarch64"]
	if curl.Classification != protocol.PatchImportant || len(curl.CVEs) != 14 || curl.CVEs[0] != "CVE-2026-11856" {
		t.Errorf("curl-minimal = %+v", curl)
	}
	if g := got["glib2-2.68.4-29.el9_9.2.aarch64"]; g.Classification != protocol.PatchModerate || !reflect.DeepEqual(g.CVEs, []string{"CVE-2026-86469"}) {
		t.Errorf("glib2 = %+v", g)
	}
	// An epoch in the name ("2:") must still match between the two listings.
	if v := got["vim-minimal-2:8.2.2637-44.el9_9.aarch64"]; !reflect.DeepEqual(v.CVEs, []string{"CVE-2026-43961"}) {
		t.Errorf("vim-minimal = %+v", v)
	}
	// Two advisories for the same package at different versions keep their own
	// CVEs, including six-digit ids.
	if a, b := got["python3-3.9.25-17.el9_9.1.aarch64"], got["python3-3.9.25-17.el9_9.aarch64"]; !reflect.DeepEqual(a.CVEs, []string{"CVE-2026-82049"}) ||
		!reflect.DeepEqual(b.CVEs, []string{"CVE-2026-116566"}) {
		t.Errorf("python3 = %+v / %+v", a, b)
	}
	if tz := got["tzdata-2026f-1.el10_2.noarch"]; tz.Classification != protocol.PatchOptional || tz.CVEs != nil {
		t.Errorf("tzdata bugfix = %+v", tz)
	}
}

func TestScanDnfWithRunnerBoundsAndFallbacks(t *testing.T) {
	t.Run("skips CVE listing when no advisories exist", func(t *testing.T) {
		calls := 0
		items, err := scanDnfWithRunner(context.Background(), func(_ context.Context, name string, args ...string) ([]byte, error) {
			calls++
			if name != "dnf" {
				t.Fatalf("command = %s", name)
			}
			return nil, nil
		})
		if err != nil || len(items) != 0 || calls != 1 {
			t.Fatalf("items=%+v err=%v calls=%d", items, err, calls)
		}
	})

	t.Run("reports advisories without CVEs when CVE listing fails", func(t *testing.T) {
		calls := 0
		items, err := scanDnfWithRunner(context.Background(), func(_ context.Context, name string, args ...string) ([]byte, error) {
			calls++
			if calls == 1 {
				return []byte("RHSA-2026:1234 Important/Sec. openssl-1:3.0.7-27.el9.x86_64\n"), nil
			}
			return nil, errors.New("scan_failed")
		})
		if err != nil || calls != 2 || len(items) != 1 || items[0].CVEs != nil {
			t.Fatalf("items=%+v err=%v calls=%d", items, err, calls)
		}
	})

	t.Run("rejects oversized advisory listing with output_limit", func(t *testing.T) {
		_, err := scanDnfWithRunner(context.Background(), func(_ context.Context, _ string, _ ...string) ([]byte, error) {
			return make([]byte, patchScanOutputLimit+1), nil
		})
		if err == nil || err.Error() != "output_limit" {
			t.Fatalf("err = %v, want output_limit", err)
		}
	})

	t.Run("ignores oversized CVE listing best-effort", func(t *testing.T) {
		calls := 0
		items, err := scanDnfWithRunner(context.Background(), func(_ context.Context, _ string, _ ...string) ([]byte, error) {
			calls++
			if calls == 1 {
				return []byte("RHSA-2026:1234 Important/Sec. openssl-1:3.0.7-27.el9.x86_64\n"), nil
			}
			return make([]byte, patchScanOutputLimit+1), nil
		})
		if err != nil || calls != 2 || len(items) != 1 || items[0].CVEs != nil {
			t.Fatalf("items=%+v err=%v calls=%d", items, err, calls)
		}
	})
}
