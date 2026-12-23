package main

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/p1ngu/rmm/internal/protocol"
)

// fakeWUA replaces the Windows Update Agent's COM objects for the script that
// follows it, so the install script runs for real without searching for or
// installing anything. Every update handed to the installer succeeds.
const fakeWUA = `
function FakeUpdate($kb, $uid, $category) {
  $kbs = [System.Collections.ArrayList]@(); if ($kb) { [void]$kbs.Add($kb) }
  [pscustomobject]@{ KBArticleIDs=$kbs; Identity=[pscustomobject]@{ UpdateID=$uid }
    Categories=@([pscustomobject]@{ CategoryID='72e7624a-5b00-45d2-b92f-e561c0a6a160' }, [pscustomobject]@{ CategoryID=$category }) }
}
$offered = @(
  (FakeUpdate '5050001' '00000000-0000-0000-0000-000000000001' 'cd5ffd1e-e932-4e3a-bf74-18bf0b1bbd83'),
  (FakeUpdate '5050002' '00000000-0000-0000-0000-000000000002' '3689BDC8-B205-4AF4-8D4A-A63924C5E9D5'),
  (FakeUpdate '' '00000000-0000-0000-0000-000000000003' '3689bdc8-b205-4af4-8d4a-a63924c5e9d5'),
  (FakeUpdate '5050004' '00000000-0000-0000-0000-000000000004' '3689bdc8-b205-4af4-8d4a-a63924c5e9d5'),
  (FakeUpdate '5050004' '00000000-0000-0000-0000-000000000005' '0fa1201d-4330-4fa8-8ae9-b877473b6441')
)
function New-Object {
  param([string]$ComObject)
  if ($ComObject -eq 'Microsoft.Update.UpdateColl') { return ,([System.Collections.ArrayList]@()) }
  $searcher = [pscustomobject]@{} | Add-Member -PassThru ScriptMethod Search { [pscustomobject]@{ Updates=$offered } }
  $downloader = [pscustomobject]@{ Updates=$null } | Add-Member -PassThru ScriptMethod Download { }
  $installer = [pscustomobject]@{ Updates=$null } | Add-Member -PassThru ScriptMethod Install {
    [pscustomobject]@{ RebootRequired=$true } | Add-Member -PassThru ScriptMethod GetUpdateResult { [pscustomobject]@{ ResultCode=2 } }
  }
  $session = [pscustomobject]@{ s=$searcher; d=$downloader; i=$installer }
  $session | Add-Member ScriptMethod CreateUpdateSearcher { $this.s }
  $session | Add-Member ScriptMethod CreateUpdateDownloader { $this.d }
  $session | Add-Member ScriptMethod CreateUpdateInstaller { $this.i }
  $session
}
`

// runFakeInstall runs the install script for a request against fakeWUA.
func runFakeInstall(t *testing.T, ids []string, featureUpdates bool) ([]protocol.PatchResultItem, bool) {
	t.Helper()
	if _, err := exec.LookPath("powershell"); err != nil {
		t.Skip("needs powershell")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := agentPowerShell(ctx, fakeWUA+windowsInstallScript(ids, featureUpdates))
	if err != nil {
		t.Fatal(err)
	}
	return parseWUAInstall(out, ids)
}

// The install script refuses a feature update in a request that is not marked
// for them, whatever the server took it for, and installs it in one that is.
func TestInstallScriptRefusesUnmarkedFeatureUpdates(t *testing.T) {
	cases := []struct {
		name           string
		ids            []string
		featureUpdates bool
		want           map[string]bool // identifier: installed
	}{
		{"unmarked", []string{"KB5050001", "KB5050002", "00000000-0000-0000-0000-000000000003"}, false,
			map[string]bool{"KB5050001": true, "KB5050002": false, "00000000-0000-0000-0000-000000000003": false}},
		{"marked", []string{"KB5050002", "00000000-0000-0000-0000-000000000003"}, true,
			map[string]bool{"KB5050002": true, "00000000-0000-0000-0000-000000000003": true}},
		{"a KB shared with another update installs only that one", []string{"KB5050004"}, false,
			map[string]bool{"KB5050004": true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			results, _ := runFakeInstall(t, c.ids, c.featureUpdates)
			if len(results) != len(c.want) {
				t.Fatalf("results = %+v", results)
			}
			for _, r := range results {
				installed, asked := c.want[r.Identifier]
				if !asked || r.Success != installed {
					t.Errorf("%s: %+v", r.Identifier, r)
				}
				if !installed && r.Error != wuaUpgradeRefused {
					t.Errorf("%s: error = %q", r.Identifier, r.Error)
				}
			}
		})
	}
}

func TestWindowsInstallScript(t *testing.T) {
	plain := windowsInstallScript([]string{"KB1", "KB2"}, false)
	if !strings.Contains(plain, "'KB1,KB2'") || !strings.Contains(plain, "$featureUpdates = $false") {
		t.Fatal("an unmarked request must list its identifiers and refuse feature updates")
	}
	if marked := windowsInstallScript([]string{"KB1"}, true); !strings.Contains(marked, "$featureUpdates = $true") {
		t.Fatal("a marked request must allow feature updates")
	}
	if strings.Contains(plain, "__") {
		t.Fatal("a placeholder was left in the script")
	}
}

func TestParseWUAInstallKeepsTheReason(t *testing.T) {
	results, reboot := parseWUAInstall(`[{"identifier":"KB1","success":false,"reboot":false,"error":"refused"},{"identifier":"KB2","success":false,"reboot":false},{"identifier":"KB3","success":true,"reboot":true}]`, nil)
	want := []protocol.PatchResultItem{{Identifier: "KB1", Error: "refused"}, {Identifier: "KB2", Error: "install failed"}, {Identifier: "KB3", Success: true, RebootRequired: true}}
	if !reboot || len(results) != len(want) {
		t.Fatalf("results = %+v, reboot %v", results, reboot)
	}
	for i := range want {
		if results[i] != want[i] {
			t.Errorf("result %d = %+v, want %+v", i, results[i], want[i])
		}
	}
}
