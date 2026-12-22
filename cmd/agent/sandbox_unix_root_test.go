//go:build !windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/p1ngu/rmm/internal/protocol"
)

// Root only (the agent as installed, on Linux and macOS): what RFC #349 Phase 2
// promises about a sandboxed script, end to end. It is not root, it cannot read
// the agent's state directory, it cannot write where only root may, it cannot
// become root through sudo, and it leaves nothing running behind it. Each denial
// has a control that shows the same probe succeeds where it should, so a probe
// that fails for another reason does not pass for a denial.
func TestSandboxAsRootCannotReadStateWriteSystemPathsEscalateOrLeaveOrphans(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs the agent running as root, as installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	stateDir := filepath.Join(t.TempDir(), "rmm-agent")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stateFile := filepath.Join(stateDir, "state.json")
	// As the agent writes it (writeDurableFile: 0600), and hardened as it hardens
	// it: by the path of the state file. The directory is 0700 on Linux and 0711
	// on macOS, where the console user's sidecar has to traverse it, so on macOS
	// it is the file's own mode that keeps a sandboxed run out.
	if err := os.WriteFile(stateFile, []byte(`{"token":"secret-agent-token"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	hardenStateDir(stateFile)

	// A directory only root may write to, standing for the system's own.
	rootOnly := filepath.Join(t.TempDir(), "system")
	if err := os.MkdirAll(rootOnly, 0o755); err != nil {
		t.Fatal(err)
	}
	// The path to both has to be traversable for the denial to come from the
	// permissions of the target, not from a closed parent.
	for dir := rootOnly; dir != "/" && dir != "."; dir = filepath.Dir(dir) {
		if info, err := os.Stat(dir); err == nil && info.Mode().Perm()&0o001 == 0 {
			_ = os.Chmod(dir, info.Mode().Perm()|0o755)
		}
	}

	probe := `echo "UID=$(id -u)"
if cat "` + stateFile + `" >/dev/null 2>&1; then echo "STATE=READABLE"; else echo "STATE=DENIED"; fi
if ( : > "` + rootOnly + `/probe" ) 2>/dev/null; then echo "SYSTEM=WRITABLE"; else echo "SYSTEM=DENIED"; fi
if ( : > "$TMPDIR/probe" ) 2>/dev/null; then echo "OWN=WRITABLE"; else echo "OWN=DENIED"; fi
if command -v sudo >/dev/null 2>&1; then echo "SUDO=$(sudo -n id -u 2>/dev/null || echo refused)"; fi
echo DONE`
	code, stdout, stderr := runScriptSpec(ctx, scriptSpec{Shell: "sh", Script: probe, Mode: protocol.ExecSandboxed})
	if code != 0 || !strings.Contains(stdout, "DONE") {
		t.Fatalf("sandboxed probe failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	got := probeValues(stdout)
	if got["UID"] == "0" || got["UID"] == "" {
		t.Errorf("the sandboxed run is root or has no identity: %v", got)
	}
	if got["STATE"] != "DENIED" {
		t.Errorf("the sandboxed run read the agent's state: %v", got)
	}
	if got["SYSTEM"] != "DENIED" {
		t.Errorf("the sandboxed run wrote where only root may: %v", got)
	}
	if got["OWN"] != "WRITABLE" {
		t.Errorf("the sandboxed run could not write to its own directory: %v", got)
	}
	if v, ok := got["SUDO"]; ok && v != "refused" {
		t.Errorf("sudo gave the sandboxed run uid %q", v)
	}

	// Control: an elevated run reads the state and writes the system directory,
	// so the denials above come from the sandbox.
	code, stdout, stderr = runScriptSpec(ctx, scriptSpec{Shell: "sh", Script: probe, Mode: protocol.ExecElevated})
	if code != 0 {
		t.Fatalf("elevated control failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if ctl := probeValues(stdout); ctl["UID"] != "0" || ctl["STATE"] != "READABLE" || ctl["SYSTEM"] != "WRITABLE" {
		t.Errorf("the elevated control did not behave as root: %v", ctl)
	}

	// A sandboxed script leaves nothing running when it ends.
	code, stdout, stderr = runScriptSpec(ctx, scriptSpec{
		Shell: "sh", Mode: protocol.ExecSandboxed,
		Script: `sleep 60 </dev/null >/dev/null 2>&1 & echo $!; exit 0`,
	})
	if code != 0 {
		t.Fatalf("orphan probe failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(stdout))
	if err != nil || pid <= 0 {
		t.Fatalf("unexpected child pid %q: %v", stdout, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && syscall.Kill(pid, 0) == nil {
		time.Sleep(50 * time.Millisecond)
	}
	if syscall.Kill(pid, 0) == nil {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("orphan pid %d survived the sandboxed script", pid)
	}
}

// probeValues reads the KEY=value lines a probe script prints.
func probeValues(stdout string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(stdout, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			out[k] = v
		}
	}
	return out
}
