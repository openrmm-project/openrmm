# Monitor a Linux backup with OpenRMM

Let a local systemd timer start the nightly backup even when the agent cannot
reach OpenRMM. A script check reads the time and exit code of the last completed
run. It needs no repository credentials.

## Run the backup on the device

Start with a working `/usr/local/sbin/backup-client`. Replace that path below
with your own command. It must wait for the backup to finish and return zero
only on success. Keep its credentials on the device, readable only by the
backup service. Install this wrapper as `/usr/local/sbin/record-backup` and
make both programs root-owned and executable only by root.

```sh
#!/bin/sh
set -eu
umask 077
dir=/var/lib/backup-status
rc=0
/usr/local/sbin/backup-client || rc=$?
finished=$(date +%s)
printf '%s %s\n' "$finished" "$rc" > "$dir/last-run.tmp"
mv -f "$dir/last-run.tmp" "$dir/last-run"
exit "$rc"
```

Save these two files under `/etc/systemd/system/`. The service creates the
private status directory. Renaming the file lets a check see either complete
result while a backup finishes.

```ini
# device-backup.service
[Service]
Type=oneshot
StateDirectory=backup-status
StateDirectoryMode=0700
ExecStart=/usr/local/sbin/record-backup
TimeoutStartSec=3h
```

```ini
# device-backup.timer
[Timer]
OnCalendar=*-*-* 02:00:00
RandomizedDelaySec=15m
Persistent=true

[Install]
WantedBy=timers.target
```

Run `systemctl daemon-reload` and `systemctl enable --now device-backup.timer`.
The [timer](https://www.freedesktop.org/software/systemd/man/latest/systemd.timer.html)
uses the device's time zone and catches up after a missed run.

## Alert on a failed or missing run

Create a Bash **script check** for the device, for example every 15 minutes.
This example assumes the agent can read the private status file. Adjust the
age thresholds to the schedule and the longest expected run.

```bash
file=/var/lib/backup-status/last-run
if [[ ! -r $file ]] || ! read -r finished rc extra < "$file" ||
   [[ ! $finished =~ ^[1-9][0-9]{9}$ || ! $rc =~ ^(0|[1-9][0-9]{0,2})$ || -n $extra ]]; then
    echo "No valid backup result"
    exit 2
fi
now=$(date +%s) || exit 2
age=$((now - finished))
echo "Last backup finished $age seconds ago with exit code $rc"
if (( rc != 0 || age < 0 || age >= 36 * 3600 )); then exit 2; fi
if (( age >= 30 * 3600 )); then exit 1; fi
exit 0
```

A failed run is visible on the next check, even after a recent success.
If the timer stops or the wrapper is killed before it writes a result, the
previous result ages into a warning and then a failure.

## Start an extra backup

For **Run now**, create a regular task on one test device, leave its schedule
disabled and use `systemctl start device-backup.service`. The
[oneshot service](https://www.freedesktop.org/software/systemd/man/latest/systemd.service.html)
keeps the task waiting for the result. Adding `--no-block` would report only
whether systemd accepted the request. Give the task a timeout longer than the
service's, for example 12,600 seconds here. Agents before 0.14.0 stop waiting
after ten minutes. See [task execution](10-monitoring-policies.md#scheduled-tasks).

On the test device, verify that a failing client fails the task and the
next check, then run a successful backup and restore a sample file. A passing
check alone cannot tell you whether a restore will work.
