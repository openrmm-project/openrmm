package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/p1ngu/rmm/internal/protocol"
)

// agentWithPolicy is an agent whose local policy is the one in a policy file.
// An empty mode leaves the agent on the default policy (full).
func agentWithPolicy(t *testing.T, mode string) *agent {
	t.Helper()
	// Connected: a patch result waits for the connection.
	a := &agent{send: make(chan []byte, 8), conn: &websocket.Conn{}}
	if mode == "" {
		return a
	}
	path := filepath.Join(t.TempDir(), "policy.json")
	raw, _ := json.Marshal(map[string]any{"execution_policy": mode, "allow_adhoc_scripts": true})
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	a.policyPath, a.policyExplicit = path, true
	return a
}

// File transfer follows the terminal: only the full policy allows it, because
// the sidecar writes as SYSTEM or root; a policy that failed to load refuses.
func TestLocalPolicyFileTransferFollowsTheTerminal(t *testing.T) {
	for _, mode := range []string{PolicyFull, PolicySandboxOnly, PolicySignedElevatedOnly, PolicyReadOnly} {
		pol := localPolicy{ExecutionPolicy: mode}
		fileErr, termErr := pol.allowFileTransfer(), pol.allowTerminal()
		if (fileErr == nil) != (termErr == nil) {
			t.Errorf("%s: file transfer = %v, terminal = %v: they must agree", mode, fileErr, termErr)
		}
		if mode == PolicyFull && fileErr != nil {
			t.Errorf("full refused file transfer: %v", fileErr)
		}
		if mode != PolicyFull && (fileErr == nil || !strings.Contains(fileErr.Error(), mode) || !strings.Contains(fileErr.Error(), "file transfer")) {
			t.Errorf("%s: refusal = %v, want one naming the policy and file transfer", mode, fileErr)
		}
	}
	broken := failClosedLocalPolicy("test", "invalid policy JSON")
	if err := broken.allowFileTransfer(); err == nil || !strings.Contains(err.Error(), "fail-closed") {
		t.Errorf("a policy that failed to load allowed file transfer: %v", err)
	}
}

// read_only allows only inventory, heartbeat and device_query: it refuses to
// install patches and to reboot. sandbox_only and signed_elevated_only restrict
// scripts and keep patching, as the RFC says. A policy that failed to load is
// read_only, with the reason.
func TestLocalPolicyPatchInstallAndRebootOnlyRefusedByReadOnly(t *testing.T) {
	for _, mode := range []string{PolicyFull, PolicySandboxOnly, PolicySignedElevatedOnly} {
		pol := localPolicy{ExecutionPolicy: mode}
		if err := pol.allowPatchInstall(); err != nil {
			t.Errorf("%s refused patch installation: %v", mode, err)
		}
		if err := pol.allowPatchReboot(); err != nil {
			t.Errorf("%s refused the patch reboot: %v", mode, err)
		}
	}
	ro := localPolicy{ExecutionPolicy: PolicyReadOnly}
	if err := ro.allowPatchInstall(); err == nil || !strings.Contains(err.Error(), "read_only") || !strings.Contains(err.Error(), "patch installation") {
		t.Errorf("read_only patch install = %v", err)
	}
	if err := ro.allowPatchReboot(); err == nil || !strings.Contains(err.Error(), "read_only") || !strings.Contains(err.Error(), "rebooting") {
		t.Errorf("read_only patch reboot = %v", err)
	}
	broken := failClosedLocalPolicy("test", "invalid policy JSON")
	if err := broken.allowPatchInstall(); err == nil || !strings.Contains(err.Error(), "fail-closed") {
		t.Errorf("a policy that failed to load allowed patch installation: %v", err)
	}
}

// What the agent decides for a session's file transfer: a file session is
// refused outside the full policy; a desktop session loses its file transfer
// and goes on; under the full policy the server's own choice stands.
func TestSessionFileTransferFollowsTheLocalPolicy(t *testing.T) {
	no, yes := false, true
	files := protocol.RemoteStartMsg{SessionID: "f", Kind: protocol.RemoteKindFiles}
	desktop := protocol.RemoteStartMsg{SessionID: "d", Kind: protocol.RemoteKindDesktop}
	desktopNoFiles := protocol.RemoteStartMsg{SessionID: "d2", Kind: protocol.RemoteKindDesktop, AllowFiles: &no}
	desktopFiles := protocol.RemoteStartMsg{SessionID: "d3", Kind: protocol.RemoteKindDesktop, AllowFiles: &yes}

	full := agentWithPolicy(t, PolicyFull)
	if allow, err := full.sessionFileTransfer(files); !allow || err != nil {
		t.Errorf("full: file session = %v, %v", allow, err)
	}
	if allow, err := full.sessionFileTransfer(desktop); !allow || err != nil {
		t.Errorf("full: desktop without a choice = %v, %v", allow, err)
	}
	if allow, err := full.sessionFileTransfer(desktopNoFiles); allow || err != nil {
		t.Errorf("full: the server turned file transfer off and the agent turned it on: %v, %v", allow, err)
	}
	if allow, err := agentWithPolicy(t, "").sessionFileTransfer(desktopFiles); !allow || err != nil {
		t.Errorf("default policy: desktop with files = %v, %v", allow, err)
	}

	for _, mode := range []string{PolicySandboxOnly, PolicySignedElevatedOnly, PolicyReadOnly} {
		a := agentWithPolicy(t, mode)
		allow, err := a.sessionFileTransfer(files)
		if allow || err == nil || !strings.Contains(err.Error(), mode) {
			t.Errorf("%s: file session = %v, %v, want a refusal naming the policy", mode, allow, err)
		}
		for _, rs := range []protocol.RemoteStartMsg{desktop, desktopFiles} {
			if allow, err := a.sessionFileTransfer(rs); allow || err != nil {
				t.Errorf("%s: desktop session %s = %v, %v, want it to go on without file transfer", mode, rs.SessionID, allow, err)
			}
		}
	}
}

// Only allow_remote_desktop=false refuses a desktop session, under any execution
// policy, and it leaves file sessions to the execution policy.
func TestDesktopSessionIsRefusedOnlyWhenThePolicySaysSo(t *testing.T) {
	desktop := protocol.RemoteStartMsg{SessionID: "d", Kind: protocol.RemoteKindDesktop}
	files := protocol.RemoteStartMsg{SessionID: "f", Kind: protocol.RemoteKindFiles}
	with := func(policy string) *agent {
		t.Helper()
		path := filepath.Join(t.TempDir(), "policy.json")
		if err := os.WriteFile(path, []byte(policy), 0o600); err != nil {
			t.Fatal(err)
		}
		return &agent{policyPath: path, policyExplicit: true}
	}
	for _, mode := range []string{PolicyFull, PolicySandboxOnly, PolicySignedElevatedOnly, PolicyReadOnly} {
		off := with(`{"execution_policy":"` + mode + `","allow_remote_desktop":false}`)
		if allow, err := off.sessionFileTransfer(desktop); allow || err == nil || !strings.Contains(err.Error(), "allow_remote_desktop=false") {
			t.Errorf("%s with the desktop off: %v, %v", mode, allow, err)
		}
		if got := off.effectiveLocalPolicy().inventorySummary()["allow_remote_desktop"]; got != false {
			t.Errorf("%s: the inventory does not report the desktop as off: %v", mode, got)
		}
		on := with(`{"execution_policy":"` + mode + `","allow_remote_desktop":true}`)
		if _, err := on.sessionFileTransfer(desktop); err != nil {
			t.Errorf("%s with the desktop on: %v", mode, err)
		}
	}
	if allow, err := with(`{"allow_remote_desktop":false}`).sessionFileTransfer(files); !allow || err != nil {
		t.Errorf("a file session under full: %v, %v", allow, err)
	}
	// The desktop is the way left to repair a policy that cannot be read.
	if _, err := with(`{not json`).sessionFileTransfer(desktop); err != nil {
		t.Errorf("a policy that failed to load refused the desktop: %v", err)
	}
}

// A refused file session reaches the technician as a notice with the reason,
// the way a failed sidecar does, and never starts the sidecar.
func TestStartRemoteSessionRefusesAFileSessionUnderTheLocalPolicy(t *testing.T) {
	got := make(chan []byte, 1)
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		if _, raw, err := conn.ReadMessage(); err == nil {
			got <- raw
		}
	}))
	defer server.Close()

	a := agentWithPolicy(t, PolicySandboxOnly)
	a.wsURL = "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/agent"
	// No sidecar can be fetched or started here: a session that got past the
	// policy would fail differently, and the notice below would not match.
	a.startRemoteSession(protocol.RemoteStartMsg{SessionID: "s", Kind: protocol.RemoteKindFiles, AgentTicket: "ticket-1"})

	select {
	case raw := <-got:
		var notice struct{ T, Text string }
		if err := json.Unmarshal(raw, &notice); err != nil {
			t.Fatalf("notice is not JSON: %v", err)
		}
		if notice.T != "notice" || !strings.Contains(notice.Text, "sandbox_only") || !strings.Contains(notice.Text, "file transfer sessions are disabled") {
			t.Fatalf("notice = %+v", notice)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the technician never learned why the file session did not open")
	}
}

// read_only answers an install request with a failure for every identifier,
// with the reason, and reaches no package manager. A control under sandbox_only
// shows the same request still installing.
func TestHandlePatchInstallRefusedByReadOnlyAndAllowedElsewhere(t *testing.T) {
	var installs atomic.Int32
	var featureUpdates atomic.Int32
	install := func(m protocol.PatchInstallMsg) ([]protocol.PatchResultItem, bool) {
		installs.Add(1)
		if m.FeatureUpdates {
			featureUpdates.Add(1)
		}
		var out []protocol.PatchResultItem
		for _, id := range m.Identifiers {
			out = append(out, protocol.PatchResultItem{Identifier: id, Success: true})
		}
		return out, false
	}
	ids := []string{"openssl", "vim"}

	ro := agentWithPolicy(t, PolicyReadOnly)
	ro.patchInstaller = install
	ro.handlePatchInstall(protocol.PatchInstallMsg{RequestID: "r-ro", Identifiers: ids})
	if installs.Load() != 0 {
		t.Fatal("read_only reached the installer")
	}
	res := nextPatchResult(t, ro)
	if res.RequestID != "r-ro" || len(res.Results) != len(ids) || res.RebootRequired {
		t.Fatalf("read_only result = %+v", res)
	}
	for i, item := range res.Results {
		if item.Success || item.Identifier != ids[i] || !strings.Contains(item.Error, "read_only") || !strings.Contains(item.Error, "patch installation") {
			t.Errorf("read_only item %d = %+v", i, item)
		}
	}
	// Windows feature updates come in a request of their own.
	ro.handlePatchInstall(protocol.PatchInstallMsg{RequestID: "r-up", Identifiers: ids[:1], FeatureUpdates: true})
	if res := nextPatchResult(t, ro); installs.Load() != 0 || res.RequestID != "r-up" || len(res.Results) != 1 || res.Results[0].Success ||
		!strings.Contains(res.Results[0].Error, "read_only") {
		t.Fatalf("read_only feature update: %d installs, result %+v", installs.Load(), res)
	}

	for _, mode := range []string{PolicySandboxOnly, PolicySignedElevatedOnly, ""} {
		a := agentWithPolicy(t, mode)
		a.patchInstaller = install
		a.handlePatchInstall(protocol.PatchInstallMsg{RequestID: "r-" + mode, Identifiers: ids, FeatureUpdates: mode == PolicySandboxOnly})
		res := nextPatchResult(t, a)
		if len(res.Results) != len(ids) || !res.Results[0].Success {
			t.Errorf("%q: the install did not go through: %+v", mode, res)
		}
	}
	if installs.Load() != 3 || featureUpdates.Load() != 1 {
		t.Fatalf("installer ran %d times (%d for feature updates), want 3 (every policy but read_only) and 1", installs.Load(), featureUpdates.Load())
	}
}

// A reboot a read_only device is asked for does not happen; elsewhere it does.
func TestHandlePatchRebootRefusedByReadOnlyAndAllowedElsewhere(t *testing.T) {
	var delays []int
	reboot := func(d int) { delays = append(delays, d) }

	ro := agentWithPolicy(t, PolicyReadOnly)
	ro.rebooter = reboot
	ro.handlePatchReboot(protocol.RebootMsg{DelaySeconds: 60})
	if len(delays) != 0 {
		t.Fatalf("read_only rebooted the device: %v", delays)
	}

	for _, mode := range []string{PolicySandboxOnly, PolicySignedElevatedOnly, ""} {
		a := agentWithPolicy(t, mode)
		a.rebooter = reboot
		a.handlePatchReboot(protocol.RebootMsg{DelaySeconds: 120})
	}
	if len(delays) != 3 || delays[0] != 120 {
		t.Fatalf("reboots = %v, want one under every policy but read_only", delays)
	}
}

func nextPatchResult(t *testing.T, a *agent) protocol.PatchResultMsg {
	t.Helper()
	select {
	case frame := <-a.send:
		var env protocol.Envelope
		if err := json.Unmarshal(frame, &env); err != nil || env.Type != protocol.MsgPatchResult {
			t.Fatalf("frame = %s (%v)", frame, err)
		}
		var res protocol.PatchResultMsg
		if err := json.Unmarshal(env.Data, &res); err != nil {
			t.Fatal(err)
		}
		return res
	case <-time.After(2 * time.Second):
		t.Fatal("no patch result was queued")
		return protocol.PatchResultMsg{}
	}
}
