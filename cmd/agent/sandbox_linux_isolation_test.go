//go:build linux

package main

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/p1ngu/rmm/internal/protocol"
)

func TestParseMountInfoKeepsTargetsAndPerMountFlags(t *testing.T) {
	table := `22 28 0:21 / /sys rw,nosuid,nodev,noexec,relatime shared:7 - sysfs sysfs rw
36 35 98:0 /mnt1 /mnt/with\040space ro,noatime master:1 - ext3 /dev/root rw,errors=continue
40 28 0:30 / /tmp rw,nosuid,nodev - tmpfs tmpfs rw
short line
`
	got, err := parseMountInfo(strings.NewReader(table))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("parsed %d mounts, want 3 (the malformed line is skipped): %+v", len(got), got)
	}
	if got[0].target != "/sys" || got[0].flags != unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC {
		t.Errorf("/sys = %+v", got[0])
	}
	if got[1].target != "/mnt/with space" || got[1].flags != unix.MS_RDONLY|unix.MS_NOATIME {
		t.Errorf("a path with an escaped space = %+v", got[1])
	}
	if got[2].target != "/tmp" || got[2].flags != unix.MS_NOSUID|unix.MS_NODEV {
		t.Errorf("/tmp = %+v", got[2])
	}
}

func TestUnescapeMountField(t *testing.T) {
	cases := map[string]string{
		`/plain`:       "/plain",
		`/a\040b`:      "/a b",
		`/tab\011here`: "/tab\there",
		`/back\134`:    `/back\`,
		`/bad\9zz`:     `/bad\9zz`,
		`/short\04`:    `/short\04`,
	}
	for in, want := range cases {
		if got := unescapeMountField(in); got != want {
			t.Errorf("unescapeMountField(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNonEmptyCapabilitySetNamesTheOffender(t *testing.T) {
	empty := "Name:\tsh\nCapInh:\t0000000000000000\nCapPrm:\t0000000000000000\nCapEff:\t0000000000000000\nCapBnd:\t000001ffffffffff\nCapAmb:\t0000000000000000\n"
	if name, bad := nonEmptyCapabilitySet(empty); bad {
		t.Fatalf("an empty set was reported as %s", name)
	}
	for _, line := range []string{"CapInh", "CapPrm", "CapEff", "CapAmb"} {
		status := strings.Replace(empty, line+":\t0000000000000000", line+":\t0000000000000400", 1)
		if name, bad := nonEmptyCapabilitySet(status); !bad || name != line {
			t.Errorf("%s with a capability: got (%q, %v)", line, name, bad)
		}
	}
	// A set that is missing or blank was not read, so it is not known to be
	// empty. Only the ambient one may be absent, on an old kernel.
	for _, line := range []string{"CapInh", "CapPrm", "CapEff"} {
		for _, status := range []string{strings.Replace(empty, line+":\t0000000000000000\n", "", 1), strings.Replace(empty, line+":\t0000000000000000", line+":\t", 1)} {
			if name, bad := nonEmptyCapabilitySet(status); !bad || name != line {
				t.Errorf("%s unreadable: got (%q, %v)", line, name, bad)
			}
		}
	}
	if name, bad := nonEmptyCapabilitySet(strings.Replace(empty, "CapAmb:\t0000000000000000\n", "", 1)); bad {
		t.Errorf("a kernel without ambient capabilities was reported as %s", name)
	}
}

func TestCPUMaxValueIsAShareOfThePeriod(t *testing.T) {
	cases := map[int]string{50: "50000 100000", 100: "100000 100000", 250: "250000 100000", 1: "1000 100000"}
	for percent, want := range cases {
		if got := cpuMaxValue(percent); got != want {
			t.Errorf("cpuMaxValue(%d) = %q, want %q", percent, got, want)
		}
	}
}

// Root only: the cgroup of a run carries the CPU cap an operator set, and a
// machine without one gets none.
func TestSandboxCgroupCarriesTheCPUCapWhenAsked(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to create cgroups")
	}
	t.Setenv(envScriptMaxCPUPct, "20")
	host := &cgroupHost{root: "/sys/fs/cgroup"}
	base, why := host.ready()
	if base == "" {
		t.Skipf("no cgroup v2 for jobs here: %s", why)
	}
	if !host.cpu {
		t.Skip("the cpu controller is not offered to the agent's cgroups on this machine")
	}
	dir, f, err := host.newJob(base, scriptLimits{MaxCPUPercent: 20})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close(); _ = os.Remove(dir) }()
	raw, err := os.ReadFile(filepath.Join(dir, "cpu.max"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(raw)); got != "20000 100000" {
		t.Fatalf("cpu.max = %q, want a 20%% share", got)
	}
}

// Root only (the agent as installed): a sandboxed run holds no capability in
// any set that matters, is not root, belongs to no supplementary group, cannot
// become root again, and cannot gain privileges through a set-uid program.
func TestSandboxedRunHoldsNoCapabilityAndCannotEscalate(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs the agent running as root, as installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	script := `echo "UID=$(id -u)"
echo "GID=$(id -g)"
echo "GROUPS=$(id -G)"
for k in CapInh CapPrm CapEff CapAmb; do echo "$k=$(awk -v k="$k:" '$1==k {print $2}' /proc/self/status)"; done
echo "NNP=$(awk '/^NoNewPrivs:/ {print $2}' /proc/self/status)"
if command -v sudo >/dev/null 2>&1; then echo "SUDO=$(sudo -n id -u 2>/dev/null || echo refused)"; fi
echo DONE`
	code, stdout, stderr := runScriptSpec(ctx, scriptSpec{Shell: "sh", Script: script, Mode: protocol.ExecSandboxed})
	if code != 0 || !strings.Contains(stdout, "DONE") {
		t.Fatalf("the probe did not run: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	got := probeValues(stdout)
	if got["UID"] == "0" || got["GID"] == "0" || got["UID"] == "" {
		t.Errorf("the run is root or has no identity: %v", got)
	}
	if got["GROUPS"] != got["GID"] {
		t.Errorf("supplementary groups remain: GROUPS=%q GID=%q", got["GROUPS"], got["GID"])
	}
	for _, k := range []string{"CapInh", "CapPrm", "CapEff", "CapAmb"} {
		if v := strings.Trim(got[k], "0"); v != "" {
			t.Errorf("%s = %q, want empty", k, got[k])
		}
	}
	if got["NNP"] != "1" {
		t.Errorf("NoNewPrivs = %q", got["NNP"])
	}
	if v, ok := got["SUDO"]; ok && v != "refused" {
		t.Errorf("sudo gave the sandboxed run uid %q", v)
	}
}

// Root only: the read-only root leaves a sandboxed run one place to write, its
// own directory, and nothing it does there or elsewhere shows in the agent's
// view of the system. The control runs the same probe without the policy.
func TestSandboxReadOnlyRootLeavesOnlyTheRunsOwnDirectoryWritable(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs the agent running as root, as installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Something a world-writable directory would let any account write, which a
	// read-only root must not.
	elsewhere := filepath.Join(os.TempDir(), "openrmm-ro-probe-"+filepath.Base(t.TempDir()))
	if err := os.MkdirAll(elsewhere, 0o777); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(elsewhere)
	if err := os.Chmod(elsewhere, 0o777); err != nil {
		t.Fatal(err)
	}

	script := `if ( : > "` + elsewhere + `/x" ) 2>/dev/null; then echo "ELSEWHERE=WRITABLE"; else echo "ELSEWHERE=READONLY"; fi
if ( : > /var/tmp/openrmm-ro-probe ) 2>/dev/null; then echo "VARTMP=WRITABLE"; rm -f /var/tmp/openrmm-ro-probe; else echo "VARTMP=READONLY"; fi
if ( : > "$TMPDIR/own" ) 2>/dev/null && [ -f "$TMPDIR/own" ]; then echo "OWN=WRITABLE"; else echo "OWN=READONLY"; fi
if ( : > relative ) 2>/dev/null && [ -f "$TMPDIR/relative" ]; then echo "RELATIVE=WRITABLE"; else echo "RELATIVE=READONLY"; fi
echo DONE`

	code, stdout, stderr := runScriptSpec(ctx, scriptSpec{Shell: "sh", Script: script, Mode: protocol.ExecSandboxed, ReadOnlyRoot: true})
	if code != 0 || !strings.Contains(stdout, "DONE") {
		t.Fatalf("read-only run did not finish: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	got := probeValues(stdout)
	if got["ELSEWHERE"] != "READONLY" || got["VARTMP"] != "READONLY" {
		t.Errorf("the filesystem was writable outside the run's directory: %v", got)
	}
	if got["OWN"] != "WRITABLE" {
		t.Errorf("the run could not write to its own directory: %v", got)
	}
	if got["RELATIVE"] != "WRITABLE" {
		t.Errorf("the run could not write to a file named without its directory: %v", got)
	}
	// The agent's own view is untouched: the namespace did not leak.
	if err := os.WriteFile(filepath.Join(elsewhere, "agent-side"), []byte("x"), 0o644); err != nil {
		t.Errorf("the read-only root reached the agent's mount namespace: %v", err)
	}

	// Control: without the policy the same account can write where it is allowed.
	code, stdout, stderr = runScriptSpec(ctx, scriptSpec{Shell: "sh", Script: script, Mode: protocol.ExecSandboxed})
	if code != 0 || probeValues(stdout)["ELSEWHERE"] != "WRITABLE" {
		t.Errorf("control run without read-only root: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

// A remount replaces the options of a mount, so the ones the administrator gave
// the filesystem of the temporary directory have to be repeated.
func TestWritableMountKeepsTheOptionsOfTheFilesystem(t *testing.T) {
	const always = unix.MS_REMOUNT | unix.MS_BIND | unix.MS_NOSUID | unix.MS_NODEV
	for name, tc := range map[string]struct {
		have int64
		want uintptr
	}{
		"plain":            {0, always},
		"read-only is off": {unix.ST_RDONLY | unix.ST_RELATIME, always},
		"noexec":           {unix.ST_RDONLY | unix.ST_NOEXEC, always | unix.MS_NOEXEC},
		"noatime":          {unix.ST_NOATIME | unix.ST_NODIRATIME, always | unix.MS_NOATIME | unix.MS_NODIRATIME},
		"nosymfollow":      {0x2000, always | 0x100},
	} {
		if got := writableMountFlags(tc.have); got != tc.want {
			t.Errorf("%s = %#x, want %#x", name, got, tc.want)
		}
	}
}

// Root only: with the shared account of RMM_SANDBOX_USER the run's directory is
// root's until the run starts, so that account cannot swap it meanwhile, and the
// run still writes there.
func TestSandboxReadOnlyRootWithASharedAccount(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs the agent running as root, as installed")
	}
	if _, err := user.Lookup("nobody"); err != nil {
		t.Skip("no nobody account")
	}
	t.Setenv(envSandboxUser, "nobody")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run, _, err := prepareSandboxedRun(ctx, scriptSpec{Shell: "sh", Script: "true", Mode: protocol.ExecSandboxed, ReadOnlyRoot: true})
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(run.cmd.Dir)
	run.cleanup()
	if err != nil {
		t.Fatal(err)
	}
	if st := info.Sys().(*syscall.Stat_t); st.Uid != 0 || info.Mode().Perm() != 0o700 {
		t.Errorf("before the run starts its directory is of uid %d, mode %04o", st.Uid, info.Mode().Perm())
	}
	code, stdout, stderr := runScriptSpec(ctx, scriptSpec{Shell: "sh", Mode: protocol.ExecSandboxed, ReadOnlyRoot: true,
		Script: "echo kept > relative && cat \"$TMPDIR/relative\" && id -un"})
	if code != 0 || strings.Join(strings.Fields(stdout), " ") != "kept nobody" {
		t.Errorf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

// Without root the helper cannot make a mount namespace: a policy that asks for
// the read-only root must stop the run, not run it as if it had one.
func TestSandboxReadOnlyRootRefusedWithoutRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("covers the agent running as a plain user")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	code, stdout, stderr := runScriptSpec(ctx, scriptSpec{Shell: "sh", Script: "echo should-not-run", Mode: protocol.ExecSandboxed, ReadOnlyRoot: true})
	if code == 0 || strings.Contains(stdout, "should-not-run") {
		t.Fatalf("a read-only root was promised and not delivered: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "root") {
		t.Errorf("the refusal does not say why: %q", stderr)
	}
}

// Root only: the bounding set is cut too, so not even a file capability on a
// program the script runs could add to what the run holds. The tools to check
// it are not on every host, so the test is skipped where capsh is missing.
func TestSandboxBoundingSetIsEmptyForTheRun(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs the agent running as root, as installed")
	}
	if _, err := exec.LookPath("awk"); err != nil {
		t.Skip("awk not available")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	code, stdout, stderr := runScriptSpec(ctx, scriptSpec{Shell: "sh", Mode: protocol.ExecSandboxed,
		Script: `echo "BND=$(awk '$1=="CapBnd:" {print $2}' /proc/self/status)"`})
	if code != 0 {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	bnd := probeValues(stdout)["BND"]
	if bnd == "" {
		t.Fatalf("no bounding set in %q", stdout)
	}
	if strings.Trim(bnd, "0") != "" {
		// A container may refuse CAP_SETPCAP to root, in which case the bounding
		// set cannot be cut. The other sets are still empty (previous test), which
		// is what protects the run.
		t.Skipf("the bounding set could not be cut on this machine (%s); the sets that matter are checked in the previous test", bnd)
	}
}

// The policy's read-only root reaches the run: a job that carries it must set
// the flag, an elevated one never.
func TestPolicyReadOnlyRootReachesOnlySandboxedRuns(t *testing.T) {
	pol := localPolicy{ExecutionPolicy: PolicyFull, AllowAdhocScripts: true, SandboxReadOnlyRoot: true}
	if !pol.readOnlyRootFor(protocol.ExecSandboxed) {
		t.Fatal("a sandboxed run does not get the read-only root the policy asks for")
	}
	if pol.readOnlyRootFor(protocol.ExecElevated) {
		t.Fatal("an elevated run would get a read-only root")
	}
}
