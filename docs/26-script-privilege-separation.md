# 26 — Script Privilege Separation, Sandboxing, and Offline Signing

OpenRMM separates routine script execution from administrative changes across
three layers (RFC #349):

1. **Execution modes (`sandboxed` vs. `elevated`) and OS resource containment** —
   every library script, scheduled task, script check, and job declares whether
   it runs sandboxed or with full service-account privileges, and every run is
   bounded in processes, memory, and lifetime.
2. **OS-native sandboxed worker isolation** — `sandboxed` runs execute inside an
   unprivileged or restricted OS worker with isolated temporary storage,
   sanitized environment, agent state-directory denial, and orphan cleanup on
   exit.
3. **Endpoint-enforced local policy and offline Ed25519 script signing** —
   hardened endpoints can enforce a local `policy.json` (never writable by the
   server) that disables scripts entirely (`read_only`), blocks elevated scripts
   (`sandbox_only`), or requires an offline Ed25519 signature for elevated or
   all library scripts (`signed_elevated_only`, `allow_adhoc_scripts: false`).

## Execution modes

| Mode | Purpose | Default for |
|------|---------|-------------|
| `sandboxed` | Read-only checks, diagnostics, non-administrative automation | All newly created library scripts, tasks, script checks, and ad-hoc jobs |
| `elevated` | Administrative operations requiring `SYSTEM` (Windows) or `root` (Linux / macOS) | Pre-0.16 rows preserved on upgrade; explicit operator choice; high-level admin AI tools (`reboot_device`, `restart_service`, etc.); patches install through an operation of their own, not a script |

### Key invariants

- **No silent privilege elevation on upgrade or omission:** migration `058`
  preserves pre-0.16 scripts, tasks, script checks, and script jobs as
  `elevated` so existing automation does not break. New creations omit or set
  `execution_mode: "sandboxed"` by default; running `elevated` is always an
  explicit choice shown prominently during approval and policy activation.
- **Least-privileged composition for tasks:** when a scheduled task references a
  library script, it runs with `LeastPrivileged(task.execution_mode,
  script.execution_mode)` — `elevated` only when both the task and the script
  are `elevated`.
- **Tasks and script checks run library scripts only:** a task names its
  script with `script_id` and a script check with `config.script_id`; neither
  carries shell or script text of its own, and the API, chat and MCP refuse
  one that does. The script's own review, signature, execution mode and AI
  release therefore apply to everything that runs on a schedule. A script check's
  effective mode is `LeastPrivileged(check.execution_mode, script.execution_mode)`,
  resolved when the check is dispatched. Upgrading converts the code tasks and
  checks already carried into library scripts that start hidden from users
  restricted to a scope of clients. See
  [10-monitoring-policies](10-monitoring-policies.md#scheduled-tasks).
- **AI edit proposals are lower-only:** `propose_script_edit`,
  `propose_task_edit`, and `propose_check_edit` may lower `execution_mode` from
  `elevated` to `sandboxed`, never raise `sandboxed` to `elevated`. That includes
  the way around it: a proposal that gives a task or a check another library
  script is refused when what runs would then be elevated and was not before. It
  is checked when the edit is proposed and again when a person applies it.
- **Held, not failed, on agents older than `0.16.0`:** an older agent would
  ignore `execution_mode` and run a `sandboxed` script with full rights, so the
  server never sends one. Nothing is refused and nothing fails: the job is
  created (or approved) as usual and stays `pending`, the job carries
  `requires_agent_version` (`"0.16.0"`) while it waits, and the console shows
  "Update the agent to 0.16.0 or later" on the job and on the batch. It is sent
  as soon as the device reports a version that enforces the mode, on the next
  connection, with no action on the job. A downgrade after approval is held the
  same way. Cancelling a job that waits is final: it ends as failed ("canceled
  before it was sent to the device") and is never sent. This covers single runs, bulk batches (the devices that are up to
  date run, the others wait) and scheduled task runs. `elevated` workloads keep
  running on older agents during rollout. Two cases cannot wait and therefore do
  say no: an autonomous AI run (it runs now or never) is refused with the same
  message, and a sandboxed script check records an `unknown` result with the
  message instead of running.

## Resource containment

Every script run (`sandboxed` and `elevated`) is bounded by the agent:

- **Linux:** per-job cgroup v2 directory under `/sys/fs/cgroup/openrmm-scripts`
  (kernel 5.7 or later, started with `CLONE_INTO_CGROUP`) with `pids.max`
  (default `4096` tasks, a thread counts as one), `memory.max` (default 75% of
  the machine's memory, never below 512 MiB, and none on a smaller machine),
  `memory.oom.group=1` and `memory.swap.max=0`. Overridable per agent with
  `RMM_SCRIPT_MAX_PROCESSES` and `RMM_SCRIPT_MAX_MEMORY_MB` (`0` removes a
  limit; a value that is not a whole number is ignored and logged, so a typo
  never silently removes a protection). When cgroup v2 is unavailable (cgroup
  v1, an older kernel, a read-only `/sys/fs/cgroup` in a container) the agent
  logs once that the limits are not in force and falls back to process-group
  termination, plus `setrlimit` (`RLIMIT_AS` / `RLIMIT_NPROC`) for `sandboxed`
  runs. If cgroup v2 is present and creating a job cgroup fails, `sandboxed`
  fails closed while `elevated` logs a single warning and continues with
  process-group cancellation. The agent manages these cgroups itself, in the
  same hierarchy a transient systemd scope would use, so it works the same with
  or without systemd and inside containers that mount cgroup v2.
- **Optional CPU cap (Linux and Windows):** `RMM_SCRIPT_MAX_CPU_PERCENT` caps the
  processor time a run and everything it starts may use together, as a
  percentage of one processor (`50` is half a processor, `200` is two). It is
  off by default, because a cap nobody asked for only slows installers down. On
  Linux it is `cpu.max` of the job cgroup, and needs the `cpu` controller to be
  offered to the agent's cgroups (the agent says so in its log, once, if it is
  not); on Windows it is a hard CPU rate cap on the Job Object, scaled to the
  number of processors. macOS and BSD have no per-tree CPU limit to offer.
- **Windows:** per-job Windows Job Object with `ActiveProcessLimit` (default
  `1024`), `JobMemoryLimit` (same default and overrides as Linux),
  `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` and, for `sandboxed` runs,
  `JOB_OBJECT_UILIMIT_ALL`. The process is started suspended and resumed only
  once it is in the job. Failures fail closed for `sandboxed` runs.
- **macOS / BSD:** dedicated process group (`setpgid`) plus `RLIMIT_NPROC` in
  the sandboxed worker.
- **Orphan process handling:** `elevated` runs preserve intentional background
  helpers on normal exit (killing the whole tree on timeout, cancellation, or
  agent exit). `sandboxed` runs terminate all remaining processes in the cgroup,
  Job Object, or process group when the script exits. A process group can be
  left (`setsid`), so on macOS, BSD and a Linux without cgroup v2 the agent also
  ends every process that still runs under the UID of that run: a short-lived
  helper (`rmm-agent -sandbox-reap`) takes that UID as its effective id only,
  checks that it kept no privilege, and signals all it may. Its real and saved
  ids are a second one drawn for it, so what the script left running has no
  right to signal the helper back. The agent then checks that nothing is left;
  if something is, it says so in its log and does not use that UID again. This
  does not apply with `RMM_SANDBOX_USER` or an agent that is not root, because
  other processes run under those accounts too.

## OS-native sandboxed worker isolation

### Linux

- Launches via an internal self-exec helper (`rmm-agent -sandbox-exec`) with
  configuration passed over an inherited pipe (never on the command line or
  environment). The helper starts as root inside the run's cgroup, does the
  setup that needs root, then gives up every privilege itself before it
  executes the script, and checks that it did.
- Drops root privileges to an identity of its own for each run: a UID/GID drawn
  at random from `0x78000000`-`0x7FFEFFFF`, above the ids SSSD and winbind give
  to directory accounts by default, and checked against the local user and
  group databases. No account has to exist.
  Two runs on the same device therefore never share an identity, so one cannot
  read the other's environment (where a job's secret script variables are),
  open its temporary directory or signal it. Supplementary groups are cleared
  and UID/GID `0` is never used.
- `RMM_SANDBOX_USER` names one account instead, shared by every sandboxed run on
  the device. That is a deliberate choice and gives up the isolation between
  concurrent runs. An account that resolves to UID or GID `0`, or to an id above
  `2147483647` (macOS `nobody` is recorded as `-2`), is refused.
- Drops every capability, explicitly: the bounding set (`PR_CAPBSET_DROP`, as far
  as the container lets root edit it), the ambient set, keep-capabilities, the
  supplementary groups, and the effective, permitted and inheritable sets
  (`capset`). Before it executes the script the helper verifies that its user and
  group ids are the account's, that it has no supplementary group, that it
  cannot become root again, and that no capability set holds anything; any
  failure stops the run.
- Sets `PR_SET_NO_NEW_PRIVS` so setuid/setgid binaries and file capabilities
  cannot elevate the worker.
- Stages the script and sets `HOME` and `TMPDIR` inside an isolated `0700`
  per-job temporary directory owned by the worker account and removed on exit.
- Passes the script as a file only its own account can read, in both modes
  (except a `powershell` script, which PowerShell on Linux and macOS is given on
  its command line). On
  a command line, every local user and every other sandboxed run could read it
  while it runs. An `elevated` `sh` or `bash` script still runs when that file
  cannot be written, because a full disk is one of the things such scripts fix;
  its text is then on the command line, and the agent's log says so.
- Sanitizes the environment so agent credentials and internal `RMM_*` variables
  never leak (only declared `OPENRMM_PARAM_*`, approved script variables, and
  built-in `RMM_AGENT_*` / `RMM_CLIENT_*` / `RMM_SITE_*` / `RMM_CHECK_*` reach
  the script).
- Hardens `/etc/rmm-agent` to `0700` (`root:root`) with `0600` state files so
  the unprivileged worker cannot read `state.json` or agent tokens.
- **Opt-in network isolation (`network: "none"`):** creates an empty network
  namespace (`CLONE_NEWNET`, loopback only) when requested by a script check or
  local policy. Fails closed when the agent cannot unshare network namespaces.
- **Opt-in read-only root (`sandbox_readonly_root`, local policy only):** the run
  gets a mount namespace of its own in which every filesystem is read-only
  except the run's own temporary directory (`/tmp/openrmm-sandbox-*`, which is
  also its `HOME` and `TMPDIR`). The namespace is private, so nothing the helper
  mounts reaches the agent or the host. A script that writes to `/tmp`,
  `/var/tmp` or `/dev/shm` outside its own directory gets "read-only file
  system"; one that writes where `TMPDIR` points is unaffected. That directory
  belongs to root until it is a mount of its own, so nothing can be put in its
  place meanwhile, and it keeps the options of the filesystem it is on
  (`noexec`, for example). It needs the
  agent to run as root and to be allowed to create mount namespaces; where it
  cannot be had the run does not start, and the job's output says why.

### macOS and BSD

- Drops root privileges to a UID/GID of its own for each run, as on Linux (or to
  the one account `RMM_SANDBOX_USER` names), clearing supplementary groups and
  staging work in a per-job `0700` directory.
- Hardens `/etc/rmm-agent` to `0711` on macOS (traverse-only for non-root,
  preserving the per-user remote-desktop session handoff in `remote-sessions/`)
  while keeping `state.json` and outbox files `0600` root-owned.
- Fails closed if `network: "none"` or `sandbox_readonly_root` is requested (no
  Linux namespaces).

### Windows

- Spawns `sandboxed` scripts with `CreateProcessAsUserW` using a restricted
  token built via `CreateRestrictedToken`:
  - `DISABLE_MAX_PRIVILEGE` strips every privilege from the token.
  - Disables the administrative group SIDs (`BUILTIN\Administrators`,
    Power Users, Backup Operators, Account Operators and Server Operators).
  - Sets `SidsToRestrict` to `[Everyone, BUILTIN\Users, Authenticated Users,
    RESTRICTED, <logon SID if present>, <per-job random SID>]` without
    `WRITE_RESTRICTED`, so dual `AccessCheck` denies both reads and writes to
    `SYSTEM`/`Administrators`-only paths such as `C:\ProgramData\rmm-agent`
    while permitting read/execute of system binaries and DLLs.
  - Lowers `TokenIntegrityLevel` to Low Integrity (`S-1-16-4096`) for OS-wide
    No-Write-Up protection.
  - Creates a per-job temporary directory with a protected DACL granting full
    control only to `SYSTEM`, `Administrators` and the agent's own account, and
    to the per-job random SID everything except changing permissions or owners,
    plus a Low Integrity SACL (`S:(ML;OICI;NW;;;LW)`), isolating concurrent jobs
    from one another. The directory is wiped on exit, also when the script made
    a folder in it that shuts the agent out.
  - Creates that directory under `%ProgramData%\OpenRMM\sandbox`, not under the
    user's or `SYSTEM`'s temporary folder. A restricted token must be granted
    through one of its restricting SIDs as well, and the folders above a profile
    or system temp directory grant nothing to them. .NET lists each of those
    folders to expand a short name such as `RUNNER~1`, so PowerShell failed on
    its first command with "access denied" on its own working directory. The
    base directory grants `BUILTIN\Users` only read and list on itself, and
    each job directory below it keeps its own protected ACL. Any user may add
    folders to `%ProgramData%`, so the installed agent takes the folder when it
    starts, before anybody signs in, and checks both levels: one that is a
    link, or that belongs to anyone other than itself, `SYSTEM` or
    `Administrators`, is renamed to `<name>.refused-<number>`, with what it holds,
    and replaced.
  - Points `TEMP` and `TMP` at that directory. Windows PowerShell writes a test
    script there when it starts, to look for a script policy, and stays in
    `ConstrainedLanguage` whether asked to or not if it cannot.
  - Gives each run its own copy of the agent account's PowerShell module cache,
    in the job directory, and points `PSModuleAnalysisCachePath` at it. The run
    cannot open the original, and without a cache PowerShell reads the installed
    modules to find the first command a script uses, which takes many seconds.
    The agent copies only a regular file with the header of a module cache. If
    the account has no cache yet, scripts start slowly in either mode until
    Windows PowerShell has written one.
  - When the agent runs as `LocalSystem`, as installed, runs the script as
    `NT AUTHORITY\LocalService`, the account with the fewest rights that Windows
    has for a service, on top of everything above. A restricted token of
    `SYSTEM` is still a token of `SYSTEM`: a Windows service that works for its
    callers and looks only at who they are would take the script for the agent.
    `whoami` in a sandboxed script therefore prints `nt authority\local service`.
    Rules made for that account, or for ordinary accounts where `SYSTEM` is
    exempt (AppLocker, for example), apply to sandboxed scripts. An agent
    somebody starts by hand cannot change accounts and keeps that person's.
  - Gives each run a logon session of its own, again when the agent runs as
    `LocalSystem`. The session is what Windows signs in with on the network: in
    the agent's own, a script would be the computer's account in its domain, and
    in one shared by several runs it could use a share another script had
    connected to with a password. The run keeps the network, but signs in nowhere
    by itself: a script that needs a share or another service names an account for
    it (for example with script variables), or runs `elevated`. The Security event
    log records each such run as a logon of `LOCAL SERVICE` (type 5) and one of
    type 9 (new credentials) for `openrmm-sandbox`, a name that is not an account.
  - Opens what a run creates, its own process included, to its per-job SID and
    not to one that every sandboxed run carries, nor to Local Service, which
    other services run as. One run cannot open, read or end the process of
    another, and neither can such a service.
  - Makes the per-job SID the owner of what a run creates when the agent runs as
    `LocalSystem`. Windows lets an owner change the permissions, and otherwise
    the owner would be Local Service. A script can also create a folder for its
    owner alone and use it, as Python does for every temporary folder.
  - Checks the identity before it uses it: the account, the groups, that no
    administrative group came along, and that the logon session is neither the
    agent's nor the one Windows services share as Local Service. `RESTRICTED`
    is not a group of the run either, because the sandboxes of other programs
    open their own processes to it. If any of this is not so, the script does
    not run.
  - When the agent runs as `LocalSystem`, gives each run a window station and a
    desktop of its own, which only `SYSTEM` and the per-job SID may open. Windows
    looks for them under the name of the run's logon session when a program such
    as PowerShell starts, and the run may not create them itself. The run shares
    no windows with another run, nor with the services that run as `LocalSystem`,
    which have one station in common. A program that opens a console or a window
    of its own starts there, and nobody sees it, as with any Windows service. If
    the station or the desktop cannot be created, the script does not run.
- **Opt-in PowerShell `ConstrainedLanguageMode` (`constrained_language: true`):**
  the agent puts `$ExecutionContext.SessionState.LanguageMode =
  'ConstrainedLanguage'` in front of the script, so the mode applies from its
  first statement and the script cannot leave it. (The `__PSLockdownPolicy`
  environment variable is not used: Windows PowerShell ignores it unless it is
  set for the whole machine. The name stays reserved so script variables cannot
  set it.) Treat the mode as defence in depth, not as the boundary: a script can
  still start another PowerShell process, which is not constrained. The boundary
  is the restricted token and Low Integrity level above.

## Local endpoint policy (`policy.json`)

An endpoint administrator can place a read-only `policy.json` beside
`state.json` (for example `/etc/rmm-agent/policy.json` on Linux/macOS or
`C:\ProgramData\rmm-agent\policy.json` on Windows), or point the agent at a
specific path via `-policy-file` / `RMM_POLICY_FILE`. Additional trusted script
signing public keys can also be passed via `-script-signing-public-key` /
`RMM_SCRIPT_SIGNING_PUBLIC_KEY`.

```json
{
  "execution_policy": "signed_elevated_only",
  "allow_adhoc_scripts": false,
  "script_signing_public_keys": [
    "<base64-or-hex-32-byte-ed25519-public-key>"
  ],
  "sandbox_network": "none",
  "sandbox_constrained_language": true,
  "sandbox_readonly_root": true,
  "allow_remote_desktop": true
}
```

### Policy modes

| `execution_policy` | Built-in queries & checks | `sandboxed` scripts | `elevated` scripts | Interactive terminal | File transfer | Patch install & reboot |
|--------------------|---------------------------|---------------------|--------------------|----------------------|---------------|------------------------|
| `full` *(default)* | Allowed | Allowed | Allowed | Allowed | Allowed | Allowed |
| `sandbox_only` | Allowed | Allowed | **Refused** | **Refused** | **Refused** | Allowed |
| `signed_elevated_only` | Allowed | Allowed | **Valid Ed25519 signature required** | **Refused** | **Refused** | Allowed |
| `read_only` | Allowed | **Refused** | **Refused** | **Refused** | **Refused** | **Refused** |

*File transfer* is the file session and the file transfer inside a desktop
session: the remote module reads and writes as `SYSTEM` or root, so putting a
file in a system folder is running elevated code by another name. Outside
`full`, a file session is refused with the reason (the technician sees it, as
for a failed remote module) and a desktop session opens without its file
transfer. No execution policy closes the desktop itself; `allow_remote_desktop`
does (see below).

*Patch install & reboot*: `read_only` allows only inventory, heartbeat and
`device_query`, so the device answers a patch install request with a failure for
every identifier, naming the policy, and does not reboot. A patch **scan** is
inventory and keeps working, and so does the signed self-update, so security
fixes still reach the device. `sandbox_only` and `signed_elevated_only`
restrict scripts and leave patching alone.

Additional fields:

- `allow_adhoc_scripts` (default `true`): when `false`, ad-hoc scripts and
  unsigned library scripts are refused even in `sandboxed` mode, for jobs, tasks
  and script checks alike; only signed library scripts carrying a `script_id` and
  valid Ed25519 signature run.
- `sandbox_network`: set to `"none"` to force empty network namespaces on every
  sandboxed run on Linux even if the server did not request it.
- `sandbox_constrained_language`: set to `true` to force PowerShell
  `ConstrainedLanguageMode` on every sandboxed PowerShell run on Windows.
- `sandbox_readonly_root`: set to `true` to give every sandboxed run on Linux a
  read-only filesystem except its own directory. Refused on Windows and macOS,
  as `network: "none"` is.
- `allow_remote_desktop` (default `true`): when `false`, the device refuses
  native remote sessions that show and control the desktop, and the technician
  sees the reason. Whoever controls a desktop can start programs on it, so set it
  on a device that must not depend on trusting the server. A policy that cannot
  be read does not turn the desktop off: with scripts, terminal, file transfer
  and patches refused, it is the way left to repair the file. MeshCentral has an
  agent of its own and is not covered.

A field that is present must have a value: `null` and an empty or blank text,
also as an item of a list, are refused like a malformed file, so a template
nobody filled in does not fall back to the permissive default.

### Putting the file in place

The agent trusts the file only if an ordinary user could not have written it,
and it does not ignore one it distrusts: it falls back to `read_only` (see
below). So how the file gets there matters as much as what it says.

**Windows.** The file's **owner must be SYSTEM, Administrators or
TrustedInstaller**, and no other principal may hold a write right on it (write
data, append, extended attributes, attributes, delete, change permissions or take
ownership). Having no write entry for ordinary users is not enough on its own. The
check runs in the service, which runs as SYSTEM.

- [`scripts/set-local-policy.ps1`](../scripts/set-local-policy.ps1) writes the file
  with all of that right: a temporary file in the same directory, UTF-8 without a
  byte order mark, SYSTEM and Administrators only, owner Administrators, then one
  replace so the agent never reads half a file or finds none. It refuses an
  unknown mode, a malformed key, or an existing directory that is a link, that
  belongs to an ordinary user or that one can write to (they could swap the file
  while it is written), or one below a folder such a user could rename, before
  writing anything, and checks the result.
  Run it elevated, by hand or from an Intune or Group Policy startup script; it
  works on a machine that has the agent and on one that does not yet:

  ```powershell
  .\set-local-policy.ps1 -Mode signed_elevated_only -ScriptSigningPublicKey '<key>'
  .\set-local-policy.ps1 -Mode sandbox_only -DisallowAdhocScripts -ConstrainedLanguage
  .\set-local-policy.ps1 -Mode sandbox_only -DisallowRemoteDesktop
  .\set-local-policy.ps1 -Remove     # back to the default policy (full)
  ```

- Writing the file some other way, **copy it, do not move it**. `Move-Item` from a
  user's folder keeps that user as the owner and the folder's permissions, so the
  agent refuses the file and the endpoint stays in `read_only` until someone
  recreates it. Set the owner and permissions as above, or copy from a location
  only administrators can write.
- With Group Policy Preferences (Files), choose the action **Update**, not
  **Replace**. Replace deletes and recreates the file, and while it is missing at
  the default path the agent runs with the default policy (`full`), the least
  restrictive one, for as long as the gap lasts. *Update* rewrites it in place.
- The installer warns when it finds an existing `policy.json` that the agent
  would refuse (an owner that is not SYSTEM or Administrators, or a write entry
  for anyone else), because an ordinary user can create the agent directory and a
  file in it before the first install. The warning does not stop the install.
- The directories above the file count as well: whoever can rename one of them
  can take the file away. Each must belong to SYSTEM, Administrators or
  TrustedInstaller, give nobody else the right to delete what it holds, and be a
  real directory, not a link. `C:\` and `C:\ProgramData` are, as Windows sets
  them up.

**Linux and macOS.** The file and its directory must be owned by root and not
writable by group or others, and so must every directory above, except that one
with the sticky bit (such as `/tmp`) may be shared. A link on the way (`/etc` is
one on macOS) must be root's too, and so must the directories it leads through.
Create it with:

```bash
sudo install -o root -m 0644 policy.json /etc/rmm-agent/policy.json
```

**Reinstalling the agent.** `policy.json` stays where it is. When the service
was given `-policy-file` or `-script-signing-public-key`, both installers read
them from the existing service and keep them, and stop before changing anything
if they cannot read them. They also stop when the service sets
`RMM_POLICY_FILE` or `RMM_SCRIPT_SIGNING_PUBLIC_KEY` as a variable in the
definition they would replace: give the service the option instead. On systemd a
drop-in (`systemctl edit`) is kept and needs nothing.

**Checking the effect.** The agent reads the file on every job, so there is
nothing to restart. What it applies is in the device's inventory
(`GET /api/devices/{id}/inventory`) under `local_policy`: `execution_policy`,
`allow_adhoc_scripts`, the fingerprints of the trusted signing keys,
`allow_remote_desktop: false` when the desktop is off and, when the file was
refused, `fail_closed: true`. The console does not show this field yet.

### Fail-closed integrity checks

The policy file is re-read on every evaluation so GPO/MDM updates apply without
restarting the agent. The agent opens the file once, without following a link,
and checks and reads that same open file, so it cannot be swapped in between. If
an explicit `-policy-file` is missing, if the file is a symlink/reparse point, if
permissions/ownership of the file or of a directory above it allow modification
by non-privileged users (non-root on Unix; on Windows an owner that is not
SYSTEM, Administrators or TrustedInstaller, or a write entry for any other
principal), if the JSON is malformed, contains unknown fields or a field without
a value, or if any
public key is invalid, the agent fails closed to `read_only` with
`allow_adhoc_scripts: false` and refuses script execution, interactive
terminal sessions, file transfer, patch installation and reboots.

Active policy metadata (mode, `allow_adhoc_scripts`, public-key fingerprints,
and any fail-closed flag — never private keys) is reported in agent inventory
under `local_policy`.

## Offline Ed25519 script signing

Script signing uses an organization-owned Ed25519 keypair completely separate
from OpenRMM's release signing key (`RMM_UPDATE_PUBLIC_KEY`) and uses a
distinct domain-separated format (`rmm-script-ed25519-v1`, SHA-256 prefix
`"openrmm-script-signature-v1\x00"`), so a binary update signature can never be
replayed as a script signature.

### 1. Generate a script signing keypair offline

```bash
rmm-sign -gen-script-key
```

Store `RMM_SCRIPT_SIGNING_KEY` offline (never on the OpenRMM server) and
distribute `RMM_SCRIPT_SIGNING_PUBLIC_KEY` to endpoints via `policy.json` or
service flags.

### 2. Sign a library script

1. In the console, open the library script and click **Get signing payload**
   (or call `GET /api/scripts/{id}/signing-payload`).
2. Download or copy the canonical JSON payload — it binds `version`, `shell`,
   `execution_mode`, `body`, declared `params` (names, kinds, enum values or
   regex patterns), and declared `variables` names.
3. On the offline signing workstation:

```bash
export RMM_SCRIPT_SIGNING_KEY="<base64-private-key>"
rmm-sign -sign-script payload.json
# prints: rmm-script-ed25519-v1 <base64-signature>
```

You can also verify locally before uploading:

```bash
rmm-sign -verify-script -sig "rmm-script-ed25519-v1 ..." \
  -script-public-key "$RMM_SCRIPT_SIGNING_PUBLIC_KEY" payload.json
```

### 3. Attach the signature and deploy

Paste the `rmm-script-ed25519-v1 ...` line in the script editor's **Offline
script signature** panel (or call `PUT /api/scripts/{id}/signature` with
`{signature, content_hash}`).

- Editing `shell`, `body`, `params`, `variables`, or `execution_mode` revokes
  the stored signature atomically in the database and writes a
  `script.signature.revoked` audit entry.
- Running a signed library script (from a device, the script editor, bulk
  deploy, a scheduled task, or AI pre-approved autonomy) snapshots the
  signature and the signed parameter/variable declarations onto the job. A script
  check that runs a signed script sends them to the device each time.
- A signature covers one execution mode. A task or check set to `sandboxed` that
  runs a script signed as `elevated` lowers the mode, so it runs without the
  signature, and a device that asks for one refuses it: sign the script as
  `sandboxed`, or set the task or check to `elevated`. A script check gives a
  script no parameters, and neither does a task, so a device that verifies
  signatures refuses there a script that declares any.
- On the endpoint, the agent verifies the Ed25519 signature over the exact
  received `shell`, `execution_mode`, `script`, `script_param_defs`, and
  `script_var_names`, and then validates the runtime `params` and `vars`
  against those signed declarations locally — preventing a compromised server
  from injecting out-of-policy parameters or undeclared variables into a signed
  script, or from leaving a declared one out. The built-in `RMM_*` variables are
  not declared, so each must be one line of at most 1,024 characters; treat them
  as data in a signed script.

## What this does and does not give you

- **`elevated` is not contained against itself.** An elevated script runs with
  the agent's own rights (`root` / `SYSTEM`) and can undo any restriction here.
  The limits bound runaway scripts; the privilege boundary is the `sandboxed`
  mode, the approval it needs to be raised, and the endpoint policy.
- **Dropping privileges needs a root agent.** On Linux and macOS a `sandboxed`
  run changes to the worker account only when the agent runs as `root` (the
  installers do). An agent started by an ordinary user runs the script as that
  user, still in its own temporary directory, resource limits and
  `NO_NEW_PRIVS`. With no usable worker account the run fails; it never falls
  back to `root`.
- **Containers that map few ids.** The agent changes to a UID above 2^30. A
  kernel that maps only a low range (some unprivileged containers) refuses it,
  the run does not start, and the job's output says to set `RMM_SANDBOX_USER` to
  an account inside that range. It never falls back to a shared or a more
  privileged identity.
- **No account to create.** Each `sandboxed` run gets an identity of its own
  and gives it back when it ends, so nothing is shared with other services or
  with a concurrent run. Files a script leaves outside its own directory (for
  example in `/var/tmp`) stay owned by a UID nothing else uses.
- **Network isolation and the read-only root are Linux-only and opt-in.**
  `network: "none"` (from a script check or `policy.json`) gives the run an
  empty network namespace, and `sandbox_readonly_root` (`policy.json` only)
  gives it a read-only filesystem. On Windows and macOS the request is refused
  rather than ignored.
- **With a Windows agent that somebody starts by hand, a sandboxed script cannot
  use a folder it creates for its owner alone**, such as Python's
  `tempfile.TemporaryDirectory()`. The owner is then the person, and the sandbox
  keeps out what only that person may open. The installed service has no such
  limit.
- **A signature authenticates content, not the decision to run it.** A
  signature proves the key holder approved that exact script, mode, parameters
  and variable names. It does not stop whoever controls the server from asking a
  device that pins the key to run that signed script again, or with a different
  allowed parameter value. Use `sandbox_only` where the device should never run
  an elevated script at all. The sandbox options of a script check (`network`,
  `constrained_language`) belong to the check and are not signed: a device that
  must have them sets `sandbox_network` and `sandbox_constrained_language` in its
  own `policy.json`.
- **The policy covers script jobs, script checks, the interactive terminal, file
  transfer, (in `read_only`) patch installation and reboot, and, when
  `allow_remote_desktop` is `false`, the native remote desktop.** Built-in
  checks, device queries and patch scans are separate agent features and are not
  governed by `policy.json`. A
  reboot has no reply on the wire, so a refused one is logged on the device
  rather than reported to the server.
- **How the sandbox is tested.** CI runs the sandbox tests as an ordinary user
  and again as root on the Linux and macOS runners, and on Windows both as an
  administrator and as `SYSTEM` (through a scheduled task), so the identity
  change, the state directory denial, the capability sets, the read-only root,
  the cgroup limits and the orphan cleanup are exercised the way the installed
  agent runs. A hosted runner is still not a fleet: check a sandboxed run on a
  lab device of each system before relying on it in production.
