package scheduler

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/p1ngu/rmm/internal/models"
	"github.com/p1ngu/rmm/internal/protocol"
)

// macOS keeps files it can remove by itself when space is needed (purgeable
// space), and Finder counts them as available. The agent's disk check reads only
// what is free this moment, so a 2 TB Mac with 827 GB available read "9.1% free"
// and raised an alert.
//
// The Mac's startup disk is therefore read by a script the server sends in place
// of the agent's own disk check. The agent already runs script checks, so this
// needs no agent update. The check stays a disk space check everywhere else.

// macDiskMarker starts the script's one line of output.
const macDiskMarker = "macdisk "

// macDiskScript prints the size, the free space and, when no more than LIMIT
// percent is free, what is available counting purgeable space, all in bytes.
// Above LIMIT the answer can't change the check's outcome, so osascript, which
// security tools watch, isn't started on every Mac every five minutes. It is
// stopped after 15 seconds; then only the free space is reported.
const macDiskScript = `set -- $(df -k / | awk 'NR==2 {printf "%.0f %.0f %d", $2*1024, $4*1024, ($2 > 0 && $4*100/$2 <= LIMIT)}')
[ -n "$2" ] || { echo "cannot read the startup disk"; exit 2; }
total=$1 free=$2 low=$3 avail=
if [ "$low" = 1 ]; then
  avail=unknown
  out=$(mktemp) || exit 2
  trap 'rm -f "$out"' EXIT
  /usr/bin/osascript -l JavaScript -e '
    ObjC.import("Foundation");
    var k = "NSURLVolumeAvailableCapacityForImportantUsageKey";
    var n = $.NSURL.fileURLWithPath("/").resourceValuesForKeysError($([k]), null).objectForKey(k);
    n ? String(n.js) : ""' >"$out" 2>/dev/null &
  pid=$!
  i=0
  while kill -0 "$pid" 2>/dev/null; do
    [ "$i" -ge 60 ] && { kill "$pid" 2>/dev/null; break; }
    sleep 0.25
    i=$((i + 1))
  done
  wait "$pid" 2>/dev/null && [ -s "$out" ] && avail=$(cat "$out")
fi
echo "macdisk total=$total free=$free available=$avail"`

// macStartupDiskCheck reports whether a check reads the startup disk, the only
// one macOS keeps purgeable space on that the script knows about.
func macStartupDiskCheck(c *models.Check, agentOS string) bool {
	if c.Type != models.CheckDiskSpace || (agentOS != "darwin" && agentOS != "macos") {
		return false
	}
	var cfg struct {
		Path string `json:"path"`
	}
	_ = json.Unmarshal(c.Config, &cfg)
	return cfg.Path == "" || cfg.Path == "/"
}

// macDiskCheck turns the message for a disk check into one that runs the script.
func macDiskCheck(c *models.Check, msg protocol.RunCheckMsg) protocol.RunCheckMsg {
	limit := 100.0
	if validCheckPercent(c.WarnThreshold) && c.Hysteresis >= 0 && c.Hysteresis <= 100 {
		// One more than the check needs, against rounding.
		limit = math.Min(100, math.Ceil(*c.WarnThreshold+c.Hysteresis)+1)
	}
	config, err := json.Marshal(map[string]string{
		"shell":  models.ShellBash,
		"script": strings.Replace(macDiskScript, "LIMIT", strconv.Itoa(int(limit)), 1),
	})
	if err != nil {
		return msg
	}
	msg.Type, msg.Config = models.CheckScript, config
	return msg
}

var macDiskLine = regexp.MustCompile(`(?m)^` + macDiskMarker + `total=(\d+) free=(\d+) available=(\d+|unknown|)\s*$`)

// macDiskResult turns the script's result back into a disk check's: the value is
// the percentage available. A script result's own value is its exit code, which
// must never be read as a percentage.
func macDiskResult(res protocol.CheckResultMsg) protocol.CheckResultMsg {
	m := macDiskLine.FindStringSubmatch(res.Output)
	var total, free float64
	if m != nil {
		total, _ = strconv.ParseFloat(m[1], 64)
		free, _ = strconv.ParseFloat(m[2], 64)
	}
	if !res.Success || total <= 0 || free > total {
		res.Success, res.Value = false, nil
		return res
	}
	available, note := free, ""
	freeText := fmt.Sprintf("%s of %s", gigabytes(free), gigabytes(total))
	switch m[3] {
	case "":
		// Plenty is free: there was nothing to look up.
		note = freeText
	case "unknown":
		note = freeText + "; macOS did not say how much more it can clear"
	default:
		n, _ := strconv.ParseFloat(m[3], 64)
		if n > free && n <= total {
			available = n
			note = fmt.Sprintf("%s of %s available; %s is free now and macOS clears the rest when it is needed",
				gigabytes(available), gigabytes(total), gigabytes(free))
		} else {
			note = freeText + "; there is nothing more macOS can clear"
		}
	}
	percent := available / total * 100
	res.Value = &percent
	res.Output = fmt.Sprintf("free %.1f%% on / (%s)", percent, note)
	return res
}

func gigabytes(bytes float64) string { return fmt.Sprintf("%.0f GB", bytes/1e9) }
