# 26 — Software catalog

The fleet read by application instead of by machine. The software report
([15-reports](15-reports.md)) has one row per package per machine and answers
"what is on these machines". The catalog has **one row per application** and
answers "where is this application, and on which versions" — the question behind
keeping a fleet current, because an application installed at several versions is
one that some machines stopped updating.

Like the reports it is computed **in the database** from each device's latest
inventory, never by the AI. The console tab, the REST endpoints and the AI/MCP
tool call the same two store functions (`SoftwareCatalog` and `SoftwareInstalls`
in `internal/store/store_software.go`), so they cannot disagree about a count or
about what a principal may see. It is read-only: nothing here creates a job.

It needs no migration and no agent update. It reads the `software[]` array every
agent already reports (see [Data source](15-reports.md#data-source) in the
reports guide).

## What a row is

One entry is a **name**, a **publisher** and a **kind**.

| Field | Meaning |
|-------|---------|
| `name` | The name the operating system lists, trimmed. Compared exactly: `Claude` and `claude` are two entries. |
| `publisher` | The inventory's `manufacturer`, normalized as described below. Empty when the device reported none. |
| `kind` | `application` or `component` — see [Applications and components](#applications-and-components). |
| `devices` | Distinct devices that have it, whatever the version. |
| `os` | The agent OS values it was found on: `windows`, `darwin`, `linux`. |
| `versions` | Every version in use with its device count, highest first. |

- **The publisher is normalized before anything is counted.** A macOS agent
  reports the code-signing identity (`Developer ID Application: Google LLC
  (EQHXZ8M8AV)`) where a Windows agent reports `Google LLC`. The role prefix and
  the team id are removed in SQL, so one application installed on both is one
  row with one device count.
- **`unknown` is not a publisher.** For a bundle that is not signed, macOS has
  no identity to give and the agent passes on the word `unknown`. The catalog
  reads it as no publisher: the entry has an empty `publisher`, and shares a row
  with an install of the same name that reported none.
- **Nothing else about the publisher is rewritten.** On Linux it is dpkg's
  `Maintainer` — a name and an e-mail address, `Docker <support@docker.com>` — or
  rpm's `Vendor`, as reported. The address stays because it is often the part
  that shows a package to be the distribution's own (see below).
- **One application on several operating systems is one row** when the name,
  the normalized publisher and the kind agree. Adding the per-OS counts is exact:
  a device has one OS.
- **`devices` is not the sum of `versions`.** A device holding two versions of
  one application is counted once in `devices` and once under each version.
- **Versions are ordered the way a person reads them** — runs of digits compare
  as numbers, so `10.2` follows `9.12`. That is an ordering for display, not a
  claim about release dates: vendors do not share a scheme, and two builds of one
  release for two operating systems may carry different numbers.
- **"Multiple versions" means two or more versions that were reported.** An
  install that reported no version says nothing about which one is there, so an
  entry at one version plus some blanks has not drifted. The console filter, the
  REST consumers and the AI tool's `multiple_versions` all use this rule.

## Applications and components

An agent reports everything its operating system lists as installed, which is
not the same as the applications on the machine. macOS lists every bundle on the
disk, several hundred of which are the operating system; dpkg and rpm list every
package; Windows lists each runtime an installer left beside its application.
Every machine has that plumbing, so an unfiltered list ordered by install count
is headed by it.

The catalog therefore gives each entry a kind. A **component** ships with, is
signed as part of, or is maintained by the operating system, or is a library,
runtime or driver that exists for other software to use. Everything else is an
**application**. The rules (`softwareKind` in `internal/store/software_kind.go`)
work from the OS, the name and the publisher:

| OS | A component is |
|----|----------------|
| macOS | What Apple signs as part of the system (`Software Signing`, `macOS Software Signing`, or `Apple` when a bundle lists no signer); the unsigned Automator and Script Editor applet templates; a bundle listed under its identifier (`com.apple.ctcategories`); a helper bundle nested in an application (`Slack Helper (Renderer)`). App Store and Developer ID software — Apple's own included — stays an application. |
| Linux | A package the distribution itself maintains: dpkg's `Maintainer` or rpm's `Vendor` names Ubuntu, Debian, Canonical, Red Hat, Fedora, CentOS, Rocky, AlmaLinux, SUSE or Amazon Linux. From any other source: a name beginning `lib` (not `libre`), a `devel`, `dbg`, `dbgsym`, `doc`, `docs` or `headers` part, or a `-common`, `-data` or `-libs` ending. |
| Windows | A redistributable or Visual C++ runtime; the .NET runtime, ASP.NET Core and Windows Desktop Runtime entries (the SDK is an application); a WebView2 runtime; an update or hotfix (`(KB…)`, `Update for …`, `Security Update for …`, `Hotfix for …`); a driver package (`driver` anywhere but as the first word, so `Driver Booster` stays). |

What follows from that, and is worth knowing before trusting the default view:

- **Nothing is dropped.** Classifying an entry only decides which list it is in.
  `kind=component` and `kind=all` return the rest, and every response carries the
  number of entries of each kind.
- **On Linux, server software from the distribution's archive is a component.**
  `nginx`, `postgresql` or `openssh-server` installed from Ubuntu's repositories
  are maintained by Ubuntu and kept current by its updates
  ([16-patch-management](16-patch-management.md)), so they are listed with the
  components; the same software from its vendor's repository is an application. A
  scope of Linux servers can show no applications at all. The console says so and
  offers the components; a script or a model should ask for `kind=all`.
- **The rules know conventions, not products.** There is no list of applications
  to maintain. Where a convention cannot tell, the entry stays an application,
  because hiding a real application is the worse of the two mistakes.
- **A name can be both.** The same name and publisher can be an application on
  one operating system and a component on another; that is two rows, one of each
  kind, rather than one platform's plumbing riding into the application list.
- An operating system the rules do not know gets none: everything it reports is
  an application.

## Coverage

A device that has not sent an inventory contributes no rows, and a catalog that
did not say so would read as "nothing is installed there". Every response
therefore carries `coverage`:

- `devices` — devices in the requested scope (and the caller's access scope);
- `reporting` — of those, the ones whose latest inventory lists at least one
  software entry.

The difference is the devices missing from every count. The console shows it
beside the result count; the AI tool spells it out in its `note`.

## REST API

```
GET /api/software           ?kind=application|component|all  &scope=client|site|group&id=<uuid>
GET /api/software/installs  ?name=<exact>  &publisher=<exact>  &kind=…  &scope=…&id=…
```

Both need `reports.view`: this is the software report regrouped, so it is behind
the same permission rather than a second way to read the inventory. Both are
filtered to the caller's access scope like every report. `scope` and `id` are
optional and narrow to one client, site or department; a scope that does not
exist, or that the caller may not see, is refused with **403**.

### `GET /api/software`

```json
{
  "software": [
    {
      "name": "Google Chrome", "publisher": "Google LLC", "kind": "application",
      "devices": 14, "os": ["darwin", "windows"],
      "versions": [
        { "version": "131.0.6778.86", "devices": 12 },
        { "version": "130.0.6723.117", "devices": 2 }
      ]
    }
  ],
  "counts":   { "application": 412, "component": 2318 },
  "coverage": { "devices": 26, "reporting": 25 }
}
```

- `kind` defaults to `application`; `component` returns only components and
  `all` both. Any other value is a **400**.
- `counts` covers both kinds for the scope whatever `kind` is, so a client
  listing applications still knows how much it is not showing.
- Entries are ordered most widely installed first, then by name.

### `GET /api/software/installs`

The devices behind one entry, one row per device and version, ordered by
hostname:

```json
{
  "installs": [
    {
      "device_id": "…", "hostname": "FRONT-DESK", "description": "Reception",
      "os": "windows", "status": "online",
      "publisher": "Google LLC", "version": "130.0.6723.117",
      "client": "Acme", "site": "HQ", "department": "",
      "collected_at": "2026-12-01T10:00:00Z"
    }
  ]
}
```

- `name` is required and matched exactly, as the catalog returned it (**400**
  without it).
- `publisher`, when present, is matched exactly against the normalized
  publisher — and **an empty value is a value**: `publisher=` asks for the
  entries that report none. Left out, any publisher matches, which is what a
  caller that knows only a name wants; each row says which publisher it came from.
- `kind` keeps the devices on which the entry is of that kind. A catalog row is
  one kind, so pass the row's `publisher` and `kind` for a list that adds up to
  the row's `devices`. Left out, or `all`, every device with the name is listed.
- `collected_at` is when the device sent the inventory the row was read from. An
  offline device keeps its last snapshot, so an old time means the row describes
  the machine as it was then.

## AI / MCP tool

The same functions are exposed to the AI assistant and to MCP clients as
`software_catalog`, for callers with `reports.view`:

```
software_catalog(match?, kind?: "application"|"component"|"all", multiple_versions?,
                 name?, publisher?,
                 scope_type?: "client"|"site"|"group", scope_id?: <uuid>)
```

- **Without `name`** it returns the catalog: `software`, `total`, `counts`,
  `coverage` and a `note`. `match` keeps entries whose name or publisher contains
  the text; `multiple_versions` keeps what has drifted; `kind` defaults to
  `application`.
- **With `name`** it returns the devices behind that entry (`installs`, `total`),
  with `publisher` as in the REST endpoint. Here `kind` applies only when it is
  given: the model is naming an entry, and the default that keeps a listing short
  would silently drop the machines of an entry filed as a component.
- A fleet does not stop growing, so the answer is capped and says so: at most
  **100** entries (the most widely installed), **12** versions per entry
  (`more_versions` counts the rest) and **500** installs, with `truncated: true`
  and, in `note`, how to narrow the question. Counts are never estimated — they
  come from the database, whatever was cut from the listing.
- The requested scope is ANDed with the caller's own, as in `inventory_report`:
  naming another tenant's client narrows the answer to nothing.

The tool result — application names, versions and, with `name`, hostnames — is
sent to the configured model provider like every other tool result. Use a local
model to keep it in house ([06-ai-chat](06-ai-chat.md)).

## Console

The **Software** tab sits beside **Devices** in the Fleet section
(`openrmm/src/screens-software.jsx`) and is shown to roles with `reports.view`.

- The list is applications by default, most widely installed first, with the
  newest installed version and a marker on every entry that is on more than one.
  A selector switches to components or to both.
- **Client** and **Site** choose whose devices are counted, and that counting is
  done by the server. They are offered to roles with `clients.view`; without it
  the catalog still covers everything the account may see.
- Search, the operating-system filter and "Multiple versions" choose which rows
  are listed and **never change a count**: an application found on Windows and
  macOS keeps its fleet-wide device count under the macOS filter.
- Opening a row lists its versions and the devices that have it. Selecting a
  version narrows the device list to it. A device opens its panel from there for
  roles with `devices.view`.
- Both the list and a row's devices export to CSV in the browser, with the same
  formula guard as the reports (see
  [CSV text and spreadsheet imports](15-reports.md#csv-text-and-spreadsheet-imports)).
- An empty list says why: nothing reported yet, nothing matching the search, or
  nothing but components in the scope.
- On a narrow screen the columns fold under the name instead of running off the
  edge. The device count and the multiple-versions marker stay visible at any
  width, and so do the version, client and status of each device in an opened
  row.

## Limits

- **Latest snapshot only.** As in the reports, there is no history: the catalog
  describes each device as of its last inventory.
- **The catalog can only be as complete as the inventory.** An agent sends at
  most 600 software entries per device, in the order the operating system lists
  them. dpkg lists packages alphabetically, so a Debian or Ubuntu machine with
  more than 600 of them reports none of the ones sorted after the 600th. On
  Windows the agent reads the machine-wide uninstall registry (64- and 32-bit
  views), so software installed for one user only, or from the Microsoft Store,
  is not listed. Both are properties of the agent's collection and affect the
  software report in the same way.
- **Classification is by convention**, as described above. There is no
  per-instance list to hide or keep an entry by hand.
