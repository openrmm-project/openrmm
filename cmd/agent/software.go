package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"
)

// maxSoftware bounds the software entries in one inventory snapshot. Package
// managers set it: a Linux server often has 1,500 packages or more. An entry is
// at most six fields, 14 JSON tokens, so a full list is 70,000 of the 100,000
// the server accepts (store.maxInventoryJSONTokens), leaving the rest for
// hardware, disks and network interfaces; the server refuses a whole snapshot
// over the limit. When a device has more, the snapshot says so with
// software_truncated instead of dropping them silently.
const maxSoftware = 5000

// Software scopes. A Windows app can be installed for the whole machine or for
// one user, identified by that user's SID.
const (
	scopeMachine    = "machine"
	scopeUserPrefix = "user:"
)

// Entry keys tell two installs with one name apart while the agent builds the
// list: the uninstall key it read or the Store package (Windows), the package
// (Linux), the application bundle (macOS). They stay on the device.
const (
	keyRegistry = "reg:"
	keyAppx     = "appx:"
	keyDpkg     = "dpkg:"
	keyRpm      = "rpm:"
	keyMacApp   = "app:"
)

// softwareEntry is one software entry of the inventory.
type softwareEntry struct {
	Name         string `json:"name"`
	Version      string `json:"version"`
	Manufacturer string `json:"manufacturer"`
	Scope        string `json:"scope"`

	// Preinstalled marks an entry that came with the operating system: a Store
	// app Windows provisions for every user (Calculator, Photos, the image and
	// video extensions) or an application on macOS's read-only system volume.
	// Such entries can still need updates, so they are reported, but a console
	// can set them apart from the software someone chose to install.
	Preinstalled bool `json:"preinstalled,omitempty,string"`

	// Linux distributions publish their security advisories by source package,
	// which often has another name than the installed one (libssl3 is built from
	// openssl). dpkg names the source package and its version; rpm names the
	// source RPM file, and the architecture beside it.
	SourcePackage string `json:"source_package,omitempty"`
	SourceVersion string `json:"source_version,omitempty"`
	SourceRPM     string `json:"source_rpm,omitempty"`
	Arch          string `json:"arch,omitempty"`

	key string // see keyRegistry; never reported
}

// macSystemApps is where macOS keeps the applications it ships with.
const macSystemApps = "/System/"

// userSoftwareCachePath is where the agent keeps each user's per-user software
// from the last time that user's registry was loaded. Set from -state at
// startup; empty disables the cache (tests, and the live device query).
var userSoftwareCachePath string

func newSoftware(name, version, manufacturer, scope, key string) softwareEntry {
	return softwareEntry{Name: name, Version: version, Manufacturer: manufacturer, Scope: scope, key: key}
}

// softwareInventory is the inventory's software section.
type softwareInventory struct {
	Items   []softwareEntry // capped at maxSoftware; nil when collection failed
	Total   int             // entries before the cap
	Partial bool            // a source failed, so the list may be missing apps
}

// collectSoftware returns installed software for the inventory. A nil list
// means collection failed, which is not the same as nothing installed: the
// server must not read it as every package having been removed.
func collectSoftware() softwareInventory {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	var sw []softwareEntry
	partial := false
	switch runtime.GOOS {
	case "windows":
		sw, partial = collectWindowsSoftware(ctx, userSoftwareCachePath)
	case "linux":
		sw = softwareLinux(ctx)
	case "darwin":
		sw = softwareDarwin(ctx)
	}
	if sw == nil {
		return softwareInventory{}
	}
	return softwareInventory{Items: capSoftware(sw), Total: len(sw), Partial: partial}
}

// addSoftware puts the software section into an inventory snapshot. The
// server writes its change log only from complete lists: software_total
// tells it this agent reports truncation, and software_truncated and
// software_partial tell it when a list is incomplete.
func addSoftware(data map[string]any, sw softwareInventory) {
	data["software"] = sw.Items
	if sw.Items == nil {
		return
	}
	data["software_total"] = sw.Total
	data["software_truncated"] = sw.Total > len(sw.Items)
	if sw.Partial {
		data["software_partial"] = true
	}
}

// capSoftware keeps the first maxSoftware entries. Callers sort first, so the
// entries kept do not depend on the order the OS happened to list them in.
func capSoftware(sw []softwareEntry) []softwareEntry {
	if len(sw) > maxSoftware {
		return sw[:maxSoftware]
	}
	return sw
}

// sortSoftware orders machine-wide entries first, then by name, version and
// scope, and drops exact repeats of the same key, scope and version. Two
// installs with the same display name (32- and 64-bit, or an old copy beside a
// new one) have different keys, so both stay visible; one Store package
// installed for two users is two entries.
func sortSoftware(sw []softwareEntry) []softwareEntry {
	seen := make(map[string]bool, len(sw))
	out := sw[:0]
	for _, s := range sw {
		key := s.key + "\x00" + s.Scope + "\x00" + s.Version
		if s.key == "" {
			key = "\x00" + s.Name + "\x00" + s.Scope + "\x00" + s.Version
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if am, bm := a.Scope == scopeMachine, b.Scope == scopeMachine; am != bm {
			return am
		}
		if an, bn := strings.ToLower(a.Name), strings.ToLower(b.Name); an != bn {
			return an < bn
		}
		if a.Version != b.Version {
			return a.Version < b.Version
		}
		return a.Scope < b.Scope
	})
	return out
}

// ---- Windows ----

// windowsSoftwarePS lists, as SYSTEM:
//   - the machine-wide Uninstall keys (64- and 32-bit views);
//   - the Uninstall key of every user whose registry is loaded (signed in, or
//     held by a running process): per-user installs of browsers, meeting
//     clients and editors live there;
//   - Store/MSIX apps for all users, except Windows' own system packages and
//     frameworks;
//   - the user profiles on the machine, so a user who signed out can be told
//     apart from one who was deleted;
//   - whether the Store listing failed (partial), so the server does not read
//     the apps it could not list as removed.
//
// User SIDs are local or domain accounts (S-1-5-21-…) and Entra ID accounts
// (S-1-12-1-…); service accounts and the _Classes hives are skipped.
const windowsSoftwarePS = `$ErrorActionPreference='SilentlyContinue'
$items = New-Object System.Collections.Generic.List[object]
$user = '^S-1-(5-21|12-1)-[0-9-]+$'
function Add-Uninstall([string]$path, [string]$scope) {
  foreach ($k in @(Get-ChildItem -LiteralPath $path -ErrorAction SilentlyContinue)) {
    $p = Get-ItemProperty -LiteralPath $k.PSPath -ErrorAction SilentlyContinue
    if (-not $p -or -not $p.DisplayName) { continue }
    $items.Add([pscustomobject]@{ n = [string]$p.DisplayName; v = [string]$p.DisplayVersion; p = [string]$p.Publisher; s = $scope; h = 'reg:' + $k.Name })
  }
}
Add-Uninstall 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall' 'machine'
Add-Uninstall 'HKLM:\SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall' 'machine'
$loaded = @(Get-ChildItem -LiteralPath 'Registry::HKEY_USERS' -ErrorAction SilentlyContinue | ForEach-Object { $_.PSChildName } | Where-Object { $_ -match $user })
foreach ($sid in $loaded) { Add-Uninstall "Registry::HKEY_USERS\$sid\Software\Microsoft\Windows\CurrentVersion\Uninstall" "user:$sid" }
$profiles = @(Get-ChildItem -LiteralPath 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\ProfileList' -ErrorAction SilentlyContinue | ForEach-Object { $_.PSChildName } | Where-Object { $_ -match $user })
$partial = $false
$provisioned = @{}
foreach ($k in @(Get-ChildItem -LiteralPath 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Appx\AppxAllUserStore\Applications' -ErrorAction SilentlyContinue)) {
  $parts = $k.PSChildName -split '_'
  if ($parts.Count -ge 2) { $provisioned[$parts[0] + '_' + $parts[-1]] = $true }
}
if (Get-Command Get-AppxPackage -ErrorAction SilentlyContinue) {
  $appxErr = $null
  $pkgs = @(Get-AppxPackage -AllUsers -PackageTypeFilter Main -ErrorAction SilentlyContinue -ErrorVariable appxErr)
  if ($appxErr) { $partial = $true }
  foreach ($a in $pkgs) {
    if ([string]$a.SignatureKind -eq 'System' -or $a.IsFramework) { continue }
    $pub = [string]$a.Publisher
    if ($pub -match 'O=([^,]+)') { $pub = $Matches[1] } elseif ($pub -match 'CN=([^,]+)') { $pub = $Matches[1] }
    $sids = @($a.PackageUserInformation | Where-Object { [string]$_.InstallState -eq 'Installed' } | ForEach-Object { [string]$_.UserSecurityId.Sid } | Where-Object { $_ -match $user })
    if (-not $sids.Count) { $sids = @('') }
    $b = [bool]$provisioned[[string]$a.PackageFamilyName]
    foreach ($sid in $sids) {
      $scope = if ($sid) { "user:$sid" } else { 'machine' }
      $items.Add([pscustomobject]@{ n = [string]$a.Name; v = [string]$a.Version; p = $pub.Trim(); s = $scope; h = 'appx:' + $a.PackageFullName; b = $b })
    }
  }
}
[pscustomobject]@{ loaded = $loaded; profiles = $profiles; partial = $partial; items = $items.ToArray() } | ConvertTo-Json -Depth 3 -Compress`

// windowsSoftwareScan is what windowsSoftwarePS found.
type windowsSoftwareScan struct {
	Items    []softwareEntry
	Loaded   []string // users whose registry was loaded, so whose per-user keys were read
	Profiles []string // every user profile on the machine
	Partial  bool     // a source failed, so some installed apps may be missing
}

func scanWindowsSoftware(ctx context.Context) (*windowsSoftwareScan, error) {
	out, err := agentPowerShell(ctx, windowsSoftwarePS)
	if err != nil {
		return nil, err
	}
	return parseWindowsSoftwareScan([]byte(out))
}

var windowsUserSID = regexp.MustCompile(`^S-1-(5-21|12-1)-[0-9-]+$`)

func parseWindowsSoftwareScan(out []byte) (*windowsSoftwareScan, error) {
	var raw struct {
		Loaded   jsonStrings `json:"loaded"`
		Profiles jsonStrings `json:"profiles"`
		Partial  bool        `json:"partial"`
		Items    json.RawMessage
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(out))), &raw); err != nil {
		return nil, err
	}
	var entries []struct {
		N, V, P, S, H string
		B             bool // provisioned with Windows
	}
	items := strings.TrimSpace(string(raw.Items))
	if strings.HasPrefix(items, "{") { // PowerShell writes a one-item array as the item
		items = "[" + items + "]"
	}
	if items != "" && items != "null" {
		if err := json.Unmarshal([]byte(items), &entries); err != nil {
			return nil, err
		}
	}
	scan := &windowsSoftwareScan{Items: []softwareEntry{}, Partial: raw.Partial}
	for _, e := range entries {
		if strings.TrimSpace(e.N) == "" || !validWindowsScope(e.S) {
			continue
		}
		item := newSoftware(e.N, e.V, e.P, e.S, e.H)
		item.Preinstalled = e.B && strings.HasPrefix(e.H, keyAppx)
		scan.Items = append(scan.Items, item)
	}
	for _, sid := range raw.Loaded {
		if windowsUserSID.MatchString(sid) {
			scan.Loaded = append(scan.Loaded, sid)
		}
	}
	for _, sid := range raw.Profiles {
		if windowsUserSID.MatchString(sid) {
			scan.Profiles = append(scan.Profiles, sid)
		}
	}
	return scan, nil
}

func validWindowsScope(scope string) bool {
	if scope == scopeMachine {
		return true
	}
	sid, ok := strings.CutPrefix(scope, scopeUserPrefix)
	return ok && windowsUserSID.MatchString(sid)
}

// jsonStrings reads a JSON string array, a single string (PowerShell writes a
// one-item array as its item) or null.
type jsonStrings []string

func (s *jsonStrings) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		if one != "" {
			*s = []string{one}
		}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return err
	}
	*s = many
	return nil
}

// softwareWindows is the live list, for the device query: no cached users.
func softwareWindows(ctx context.Context) []softwareEntry {
	scan, err := scanWindowsSoftware(ctx)
	if err != nil {
		return nil
	}
	return capSoftware(sortSoftware(scan.Items))
}

// collectWindowsSoftware is the inventory's list. A user's per-user keys can
// only be read while their registry is loaded, so without help their apps
// would vanish from the inventory every time they sign out and come back when
// they sign in. The agent keeps each user's list from the last time it was
// read, and reports it while the user is signed out, until the profile itself
// is deleted.
func collectWindowsSoftware(ctx context.Context, cachePath string) ([]softwareEntry, bool) {
	scan, err := scanWindowsSoftware(ctx)
	if err != nil {
		log.Printf("inventory: software scan failed: %v", err)
		return nil, false
	}
	cache := loadUserSoftwareCache(cachePath)
	items, next := mergeUserSoftware(scan, cache)
	if cachePath != "" && !userCachesEqual(cache, next) {
		saveUserSoftwareCache(cachePath, next)
	}
	return sortSoftware(items), scan.Partial
}

// userSoftwareCache maps a user SID to the per-user registry entries read the
// last time that user's registry was loaded.
type userSoftwareCache map[string][]softwareEntry

// mergeUserSoftware adds the cached per-user registry entries of users whose
// registry is not loaded now, and returns the cache to keep: refreshed for the
// users read now, without users whose profile is gone. Store apps are read for
// all users whether or not they are signed in, so they are never cached.
func mergeUserSoftware(scan *windowsSoftwareScan, cache userSoftwareCache) ([]softwareEntry, userSoftwareCache) {
	next := userSoftwareCache{}
	loaded := map[string]bool{}
	for _, sid := range scan.Loaded {
		loaded[sid] = true
		next[sid] = []softwareEntry{}
	}
	items := append([]softwareEntry{}, scan.Items...)
	for _, it := range scan.Items {
		sid, ok := strings.CutPrefix(it.Scope, scopeUserPrefix)
		if ok && loaded[sid] && strings.HasPrefix(it.key, keyRegistry) {
			next[sid] = append(next[sid], it)
		}
	}
	profiles := map[string]bool{}
	for _, sid := range scan.Profiles {
		profiles[sid] = true
	}
	for sid, cached := range cache {
		if loaded[sid] {
			continue
		}
		// An empty profile list means the scan could not read it; keep the
		// cache rather than forget every user.
		if len(scan.Profiles) > 0 && !profiles[sid] {
			continue
		}
		next[sid] = cached
		items = append(items, cached...)
	}
	return items, next
}

// cachedSoftware is a cache entry on disk. The key is kept so that an entry read
// from the cache is told apart from its namesakes exactly as it was when the
// user was signed in; otherwise signing out would read as a change.
type cachedSoftware struct {
	softwareEntry
	Key string `json:"key"`
}

func loadUserSoftwareCache(path string) userSoftwareCache {
	if path == "" {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var stored map[string][]cachedSoftware
	if json.Unmarshal(b, &stored) != nil {
		return nil
	}
	c := userSoftwareCache{}
	// The file is the agent's own, but check what it reports all the same.
	for sid, items := range stored {
		if !windowsUserSID.MatchString(sid) {
			continue
		}
		kept := []softwareEntry{}
		for _, it := range items {
			if it.Scope == scopeUserPrefix+sid && strings.HasPrefix(it.Key, keyRegistry) && it.Name != "" {
				kept = append(kept, newSoftware(it.Name, it.Version, it.Manufacturer, it.Scope, it.Key))
			}
		}
		c[sid] = kept
	}
	return c
}

func saveUserSoftwareCache(path string, c userSoftwareCache) {
	stored := make(map[string][]cachedSoftware, len(c))
	for sid, items := range c {
		stored[sid] = []cachedSoftware{}
		for _, it := range items {
			stored[sid] = append(stored[sid], cachedSoftware{softwareEntry: it, Key: it.key})
		}
	}
	b, err := json.Marshal(stored)
	if err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		log.Printf("inventory: per-user software cache not saved: %v", err)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		log.Printf("inventory: per-user software cache not saved: %v", err)
		_ = os.Remove(tmp)
	}
}

func userCachesEqual(a, b userSoftwareCache) bool {
	return maps.EqualFunc(a, b, slices.Equal[[]softwareEntry])
}

// ---- Linux ----

// dpkgFormat and rpmFormat print one package a line, tab-separated. The source
// package fields are what distribution advisories are matched on.
const (
	dpkgFormat = "${db:Status-Abbrev}\t${Package}\t${Version}\t${source:Package}\t${source:Version}\t${Maintainer}\n"
	rpmFormat  = "%{NAME}\t%{EPOCHNUM}:%{VERSION}-%{RELEASE}\t%{SOURCERPM}\t%{ARCH}\t%{VENDOR}\n"
)

func softwareLinux(ctx context.Context) []softwareEntry {
	if out, err := exec.CommandContext(ctx, "dpkg-query", "-W", "-f="+dpkgFormat).Output(); err == nil {
		return sortSoftware(parseDpkg(out))
	}
	if out, err := exec.CommandContext(ctx, "rpm", "-qa", "--qf", rpmFormat).Output(); err == nil {
		return sortSoftware(parseRpm(out))
	}
	return nil
}

// parseDpkg reads what dpkgFormat prints. The second status letter is the
// package's state: dpkg also lists packages that were removed with their
// configuration left behind ("rc"), or that it only knows of ("un"), and those
// are not installed.
func parseDpkg(out []byte) []softwareEntry {
	sw := []softwareEntry{}
	for _, f := range tabbedLines(out, 6) {
		if len(f[0]) > 1 && (f[0][1] == 'c' || f[0][1] == 'n') {
			continue
		}
		e := newSoftware(f[1], f[2], f[5], scopeMachine, keyDpkg+f[1])
		e.SourcePackage, e.SourceVersion = f[3], f[4]
		if e.Name != "" {
			sw = append(sw, e)
		}
	}
	return sw
}

// parseRpm reads what rpmFormat prints. rpm writes "(none)" for a tag a package
// does not have; the public keys it lists as packages have no source RPM.
func parseRpm(out []byte) []softwareEntry {
	sw := []softwareEntry{}
	for _, f := range tabbedLines(out, 5) {
		for i := range f {
			if f[i] == "(none)" {
				f[i] = ""
			}
		}
		e := newSoftware(f[0], f[1], f[4], scopeMachine, keyRpm+f[0]+"."+f[3])
		e.SourceRPM, e.Arch = f[2], f[3]
		if e.Name != "" {
			sw = append(sw, e)
		}
	}
	return sw
}

// tabbedLines splits each line of out into exactly n trimmed fields; the last
// one takes whatever tabs are left.
func tabbedLines(out []byte, n int) [][]string {
	var rows [][]string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.SplitN(line, "\t", n)
		for len(f) < n {
			f = append(f, "")
		}
		for i := range f {
			f[i] = strings.TrimSpace(f[i])
		}
		rows = append(rows, f)
	}
	return rows
}

// osRelease reads the distribution's own identity from os-release: which
// release of which distribution decides the advisories that apply, and the
// platform and version alone do not name it (a derivative reports its own).
func osRelease(readFile func(string) ([]byte, error)) map[string]string {
	b, err := readFile("/etc/os-release")
	if errors.Is(err, fs.ErrNotExist) {
		b, err = readFile("/usr/lib/os-release")
	}
	if err != nil {
		return nil
	}
	out := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch k {
		case "ID", "VERSION_ID", "VERSION_CODENAME", "PRETTY_NAME":
			if v = strings.Trim(strings.TrimSpace(v), `"'`); v != "" {
				out[strings.ToLower(k)] = v
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ---- macOS ----

func softwareDarwin(ctx context.Context) []softwareEntry {
	out, err := exec.CommandContext(ctx, "system_profiler", "-json", "SPApplicationsDataType").Output()
	if err != nil {
		return nil
	}
	return sortSoftware(parseDarwinSoftware(out))
}

// parseDarwinSoftware reads the applications system_profiler finds. These are
// application bundles, not Homebrew packages, so the bundle's path tells
// them apart.
func parseDarwinSoftware(out []byte) []softwareEntry {
	var doc struct {
		Apps []struct {
			Name         string `json:"_name"`
			Version      string `json:"version"`
			Path         string `json:"path"`
			SignedBy     any    `json:"signed_by"`
			ObtainedFrom string `json:"obtained_from"`
		} `json:"SPApplicationsDataType"`
	}
	if json.Unmarshal(out, &doc) != nil {
		return nil
	}
	sw := []softwareEntry{}
	for _, a := range doc.Apps {
		if a.Name == "" {
			continue
		}
		manufacturer := a.ObtainedFrom
		for _, signer := range hardwareSlice(a.SignedBy) {
			if value := strings.TrimSpace(hardwareString(signer)); value != "" {
				manufacturer = value
				break
			}
		}
		key := ""
		if a.Path != "" {
			key = keyMacApp + a.Path
		}
		item := newSoftware(a.Name, a.Version, manufacturer, scopeMachine, key)
		item.Preinstalled = strings.HasPrefix(a.Path, macSystemApps)
		sw = append(sw, item)
	}
	return sw
}
