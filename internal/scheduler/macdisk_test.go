package scheduler

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/p1ngu/rmm/internal/hub"
	"github.com/p1ngu/rmm/internal/models"
	"github.com/p1ngu/rmm/internal/protocol"
	"github.com/p1ngu/rmm/internal/store/storetest"
)

func diskCheck(config string) *models.Check {
	warn, fail := 10.0, 5.0
	return &models.Check{Type: models.CheckDiskSpace, Name: "Disk Space", Config: json.RawMessage(config),
		WarnThreshold: &warn, ErrThreshold: &fail, Hysteresis: 2, Enabled: true,
		IntervalSec: 300, TimeoutSec: 30, FailureCount: 2, RecoveryCount: 2}
}

func TestMacDiskResult(t *testing.T) {
	exit := func(code float64) *float64 { return &code }
	for _, c := range []struct {
		name, output string
		exit         float64
		want         float64 // NaN: no value, the check fails
		text, status string
	}{
		{"purgeable space counts", "macdisk total=1995218165760 free=181089288192 available=826651151399\n", 0, 41.4, "827 GB of 1995 GB available; 181 GB is free now", models.CheckPassing},
		{"really full", "macdisk total=494384795648 free=12777553920 available=12777553920", 0, 2.6, "nothing more macOS can clear", models.CheckFailing},
		{"plenty free, not looked up", "macdisk total=1000000000000 free=332000000000 available=", 0, 33.2, "332 GB of 1000 GB", models.CheckPassing},
		{"lookup failed", "macdisk total=1000000000000 free=80000000000 available=unknown", 0, 8, "did not say", models.CheckWarning},
		{"lookup says zero", "macdisk total=1000000000000 free=80000000000 available=0", 0, 8, "nothing more", models.CheckWarning},
		{"lookup says more than the disk", "macdisk total=1000000000000 free=80000000000 available=9000000000000", 0, 8, "nothing more", models.CheckWarning},
		{"script failed: exit code is not a percentage", "cannot read the startup disk", 2, math.NaN(), "cannot read", models.CheckFailing},
		{"no output: exit code 0 is not 0% free", "", 0, math.NaN(), "", models.CheckFailing},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := macDiskResult(protocol.CheckResultMsg{Output: c.output, Value: exit(c.exit), Success: c.exit == 0})
			if math.IsNaN(c.want) != (got.Value == nil) || (got.Value != nil && math.Abs(*got.Value-c.want) > 0.05) {
				t.Fatalf("value %v, want %v", got.Value, c.want)
			}
			if !strings.Contains(got.Output, c.text) {
				t.Fatalf("output %q, want it to say %q", got.Output, c.text)
			}
			if s := computeStatus(diskCheck(`{}`), got); s != c.status {
				t.Fatalf("status %s, want %s", s, c.status)
			}
		})
	}
}

// The script itself, on a Mac: it reads a real disk, and looks purgeable space
// up only when little is free.
func TestMacDiskScript(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS only")
	}
	for limit, looksUp := range map[float64]bool{100: true, 0: false} {
		c := diskCheck(`{}`)
		c.WarnThreshold, c.Hysteresis = &limit, 0
		var cfg struct{ Shell, Script string }
		if err := json.Unmarshal(macDiskCheck(c, protocol.RunCheckMsg{}).Config, &cfg); err != nil {
			t.Fatal(err)
		}
		if limit == 0 { // macDiskCheck adds one
			cfg.Script = strings.Replace(cfg.Script, "<= 1)", "<= 0)", 1)
		}
		out, err := exec.Command(cfg.Shell, "-c", cfg.Script).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		m := macDiskLine.FindStringSubmatch(string(out))
		if m == nil || (m[3] != "") != looksUp {
			t.Fatalf("limit %v: %q, want a lookup = %v", limit, out, looksUp)
		}
	}
}

// End to end: a Mac gets the script and its answer is stored as a percentage;
// a Mac's other volumes and other systems keep the agent's own check.
func TestMacDiskCheckDispatchIntegration(t *testing.T) {
	url := os.Getenv("RMM_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("RMM_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	st := storetest.NewSchema(t, "mac_disk", url)
	live := hub.New()
	s := New(st, live, nil, nil)
	for _, c := range []struct {
		os, config string
		script     bool
	}{
		{"darwin", `{}`, true},
		{"darwin", `{"path":""}`, true},
		{"darwin", `{"path":"/"}`, true},
		{"darwin", `{"path":"/Volumes/Backup"}`, false},
		{"windows", `{}`, false},
		{"linux", `{}`, false},
	} {
		t.Run(c.os+c.config, func(t *testing.T) {
			a, err := st.CreateAgent(ctx, "disk-"+c.os, c.os, "arm64", "0.14.2", "hash", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			def := diskCheck(c.config)
			def.Attachments = models.OnAgent(&a.ID)
			check, err := st.CreateCheck(ctx, def)
			if err != nil {
				t.Fatal(err)
			}
			ch := live.Add(a.ID, func() {})
			s.dispatchChecks(ctx, a.ID, nil, nil, time.Now())
			var env protocol.Envelope
			var msg protocol.RunCheckMsg
			select {
			case frame := <-ch:
				if json.Unmarshal(frame, &env) != nil || json.Unmarshal(env.Data, &msg) != nil {
					t.Fatalf("bad frame %s", frame)
				}
			default:
				t.Fatal("no check was sent")
			}
			res := protocol.CheckResultMsg{CheckID: check.ID, ExecutionID: msg.ExecutionID, Success: true}
			want := 9.1
			if c.script {
				if msg.Type != models.CheckScript || !strings.Contains(string(msg.Config), "13)") {
					t.Fatalf("sent %s %s, want the script with a limit of 13", msg.Type, msg.Config)
				}
				code := 0.0
				res.Value, res.Output, want = &code, "macdisk total=1995218165760 free=181089288192 available=826651151399\n", 41.4
			} else {
				if msg.Type != models.CheckDiskSpace {
					t.Fatalf("sent %s, want the agent's own check", msg.Type)
				}
				res.Value, res.Output = &want, "free 9.1% on X"
			}
			if ack, err := s.OnCheckResult(ctx, a.ID, res); err != nil || !ack {
				t.Fatalf("ack=%v err=%v", ack, err)
			}
			state, err := st.GetCheckState(ctx, check.ID, a.ID)
			if err != nil || state.LastValue == nil || math.Abs(*state.LastValue-want) > 0.05 {
				t.Fatalf("stored %+v (%v), want %.1f", state, err, want)
			}
		})
	}
}
