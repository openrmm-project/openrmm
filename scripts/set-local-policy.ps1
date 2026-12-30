<#
  set-local-policy: write the OpenRMM agent's local endpoint policy (policy.json)
  with the owner and permissions the agent requires.

  Why a script: on Windows the agent runs as SYSTEM and refuses a policy file it
  cannot trust. The file must be owned by SYSTEM, Administrators or
  TrustedInstaller, and nobody else may hold a write right on it. A file that
  fails either test is not ignored: the agent falls back to `read_only` (no
  scripts, terminal, file transfer or patch installs) until an administrator
  recreates it. Copying a file in by hand is where that goes wrong: a file moved
  from a user folder keeps that user as its owner and the folder's permissions.

  What it does:
    - writes the JSON to a temporary file in the same directory, as UTF-8 without
      a byte order mark (the agent's JSON decoder rejects one);
    - gives the temporary file SYSTEM and Administrators only, owner
      Administrators, protected from inherited permissions;
    - replaces the policy file in one step, so the agent never reads a half
      written file or finds none (a missing file at the default path means the
      default policy, `full`);
    - checks the result and fails, naming the problem, if the owner or the
      permissions are not what the agent accepts.

  It can be pushed from Intune or a Group Policy startup script, or run by hand,
  on machines that already have the agent and on machines that do not yet: the
  agent directory is created with the same restrictive permissions the installer
  uses. It refuses to write into an existing directory that is a link, that
  someone other than SYSTEM and Administrators owns, or that they can write to,
  or below a directory they could swap for another.
  Run elevated. Idempotent: running it again with the same arguments leaves the
  same file. Use -Remove to delete the file (the agent returns to `full`).

  Examples:
    .\set-local-policy.ps1 -Mode sandbox_only
    .\set-local-policy.ps1 -Mode signed_elevated_only -ScriptSigningPublicKey '<base64 or hex key>'
    .\set-local-policy.ps1 -Mode full -DisallowAdhocScripts -ScriptSigningPublicKey '<key>'
    .\set-local-policy.ps1 -Remove

  After it runs, the agent reports the policy it applies under `local_policy` in
  the device's inventory (GET /api/devices/{id}/inventory): `execution_policy`,
  `allow_adhoc_scripts`, the fingerprints of the trusted keys and, when the file
  was refused, `fail_closed: true`.
#>
[CmdletBinding(DefaultParameterSetName = 'Set')]
param(
    # The agent's execution_policy: what an endpoint accepts from the server.
    [Parameter(ParameterSetName = 'Set', Mandatory = $true)]
    [ValidateSet('full', 'sandbox_only', 'signed_elevated_only', 'read_only')]
    [string]$Mode,

    # Refuse ad-hoc scripts and unsigned library scripts even when sandboxed.
    [Parameter(ParameterSetName = 'Set')]
    [switch]$DisallowAdhocScripts,

    # Ed25519 public keys (32 bytes, base64 or hex) the endpoint trusts for
    # script signatures. Public keys only: never put a private key here.
    [Parameter(ParameterSetName = 'Set')]
    [string[]]$ScriptSigningPublicKey = @(),

    # Force PowerShell ConstrainedLanguage on every sandboxed PowerShell run.
    [Parameter(ParameterSetName = 'Set')]
    [switch]$ConstrainedLanguage,

    # Refuse remote sessions that show and control the desktop.
    [Parameter(ParameterSetName = 'Set')]
    [switch]$DisallowRemoteDesktop,

    # Delete the policy file instead of writing one.
    [Parameter(ParameterSetName = 'Remove', Mandatory = $true)]
    [switch]$Remove,

    # Where the agent looks for it by default: beside its state.json.
    [string]$Path = (Join-Path $Env:ProgramData 'rmm-agent\policy.json')
)

$ErrorActionPreference = 'Stop'
$P = '[set-local-policy]'
function Log($m) { Write-Host "$P $m" }

$SystemSid = New-Object Security.Principal.SecurityIdentifier(
    [Security.Principal.WellKnownSidType]::LocalSystemSid, $null)
$AdminsSid = New-Object Security.Principal.SecurityIdentifier(
    [Security.Principal.WellKnownSidType]::BuiltinAdministratorsSid, $null)
$TrustedInstallerSid = 'S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464'
$TrustedSids = @($SystemSid.Value, $AdminsSid.Value, $TrustedInstallerSid)

# What counts as write access to the agent: the rights its own check looks for.
# As numbers: an entry may carry the generic rights (GENERIC_ALL 0x10000000,
# GENERIC_WRITE 0x40000000), which FileSystemRights has no names for. The right
# to delete what a directory holds matters on a directory only.
$WriteRights = 0x10000000 -bor 0x40000000 -bor [int](
    [Security.AccessControl.FileSystemRights]::WriteData -bor
    [Security.AccessControl.FileSystemRights]::AppendData -bor
    [Security.AccessControl.FileSystemRights]::WriteExtendedAttributes -bor
    [Security.AccessControl.FileSystemRights]::WriteAttributes -bor
    [Security.AccessControl.FileSystemRights]::Delete -bor
    [Security.AccessControl.FileSystemRights]::DeleteSubdirectoriesAndFiles -bor
    [Security.AccessControl.FileSystemRights]::ChangePermissions -bor
    [Security.AccessControl.FileSystemRights]::TakeOwnership)
# On a directory further up: what lets somebody put another directory in the
# place of one on the way. Users may add folders to ProgramData, which does not.
$SwapRights = 0x10000000 -bor [int](
    [Security.AccessControl.FileSystemRights]::Delete -bor
    [Security.AccessControl.FileSystemRights]::DeleteSubdirectoriesAndFiles -bor
    [Security.AccessControl.FileSystemRights]::ChangePermissions -bor
    [Security.AccessControl.FileSystemRights]::TakeOwnership)

# Public keys the agent accepts: 32 bytes as base64, or 64 hex digits.
function Test-PublicKey([string]$Key) {
    if ($Key -match '^[0-9a-fA-F]{64}$') { return $true }
    try { return ([Convert]::FromBase64String($Key)).Length -eq 32 } catch { return $false }
}

# SYSTEM and Administrators only, no inherited entries, owner Administrators.
function Set-PolicyAcl {
    param([string]$Target, [bool]$IsDirectory)
    $inherit = [Security.AccessControl.InheritanceFlags]::None
    if ($IsDirectory) {
        $inherit = [Security.AccessControl.InheritanceFlags]'ContainerInherit, ObjectInherit'
    }
    $none = [Security.AccessControl.PropagationFlags]::None
    $allow = [Security.AccessControl.AccessControlType]::Allow
    $full = [Security.AccessControl.FileSystemRights]::FullControl

    $acl = Get-Acl -LiteralPath $Target
    $acl.SetAccessRuleProtection($true, $false)
    foreach ($rule in @($acl.Access)) { [void]$acl.RemoveAccessRule($rule) }
    foreach ($sid in @($SystemSid, $AdminsSid)) {
        $acl.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule(
            $sid, $full, $inherit, $none, $allow)))
    }
    Set-Acl -LiteralPath $Target -AclObject $acl

    # Taking ownership needs a privilege that is not always enabled in the token,
    # so it follows the restrictive entries and its failure is judged by the
    # check below (a file owned by SYSTEM or Administrators already passes).
    try {
        $acl = Get-Acl -LiteralPath $Target
        $acl.SetOwner($AdminsSid)
        Set-Acl -LiteralPath $Target -AclObject $acl
    } catch {
        Log "WARNING: could not set the owner of ${Target}: $($_.Exception.Message)"
    }
}

# $null when the agent would accept it, otherwise what it would object to.
function Get-PolicyProblem {
    param([string]$Target, [int]$Rights = $WriteRights)
    if ((Get-Item -LiteralPath $Target -Force).Attributes -band [IO.FileAttributes]::ReparsePoint) {
        return 'a link'
    }
    $acl = Get-Acl -LiteralPath $Target
    # Whoever owns it can give themselves any right on it.
    $owner = $acl.GetOwner([Security.Principal.SecurityIdentifier]).Value
    if ($TrustedSids -notcontains $owner) { return "owned by $owner" }
    foreach ($rule in $acl.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier])) {
        if ($rule.AccessControlType -ne [Security.AccessControl.AccessControlType]::Allow) { continue }
        # About what is created below it, not about the directory itself.
        if ($rule.PropagationFlags -band [Security.AccessControl.PropagationFlags]::InheritOnly) { continue }
        if (([int]$rule.FileSystemRights -band $Rights) -eq 0) { continue }
        if ($TrustedSids -notcontains $rule.IdentityReference.Value) {
            return "writable by $($rule.IdentityReference.Value)"
        }
    }
    return $null
}

# The first directory above $Target that somebody else could swap, or $null.
function Get-ParentProblem {
    param([string]$Target)
    for ($up = Split-Path -Parent $Target; $up; $up = Split-Path -Parent $up) {
        $rights = $SwapRights
        # The root of a volume cannot be deleted, whoever may.
        if (-not (Split-Path -Parent $up)) {
            $rights = $rights -band -bnot [int][Security.AccessControl.FileSystemRights]::Delete
        }
        # Not there yet: it is created with the permissions of the last one.
        if (-not (Test-Path -LiteralPath $up)) { continue }
        $problem = Get-PolicyProblem -Target $up -Rights $rights
        if ($problem) { return "$up is $problem" }
    }
    return $null
}

# Creates $Target with its permissions, never open to others for a moment.
function New-PolicyDirectory {
    param([string]$Target)
    $acl = New-Object Security.AccessControl.DirectorySecurity
    $acl.SetSecurityDescriptorSddlForm('O:BAG:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)')
    if ($PSVersionTable.PSEdition -eq 'Core') {
        [void][IO.FileSystemAclExtensions]::CreateDirectory($acl, $Target)
    } else {
        [void][IO.Directory]::CreateDirectory($Target, $acl)
    }
}

$isAdmin = ([Security.Principal.WindowsPrincipal] [Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole(
    [Security.Principal.WindowsBuiltinRole]::Administrator)
if (-not $isAdmin) { Log 'ERROR: must run elevated (Run as Administrator)'; exit 1 }

$tmp = $null
try {
    if (-not [IO.Path]::IsPathRooted($Path)) { throw "-Path must be an absolute path: $Path" }
    $Path = [IO.Path]::GetFullPath($Path)
    $dir = Split-Path -Parent $Path
    Log "policy file: $Path"

    $existing = Get-Item -LiteralPath $Path -Force -ErrorAction SilentlyContinue
    $isLink = $false
    if ($existing) {
        $isLink = ($existing.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0
    }

    if ($Remove) {
        if (-not $existing) {
            Log 'no policy file; the agent already runs with the default policy (full)'
            exit 0
        }
        Remove-Item -LiteralPath $Path -Force
        Log 'policy file removed; the agent runs with the default policy (full)'
        exit 0
    }

    # The same input rules as the agent, so a bad key is refused here and not
    # discovered later as a device stuck in read_only.
    $keys = @()
    foreach ($entry in $ScriptSigningPublicKey) {
        foreach ($token in ($entry -split '[,;\s]+')) {
            if (-not $token) { continue }
            if (-not (Test-PublicKey $token)) {
                throw 'a script signing public key must be 32 bytes as base64 or 64 hex digits'
            }
            if ($keys -notcontains $token) { $keys += $token }
        }
    }
    if ($isLink) {
        throw "$Path is a symbolic link or reparse point, which the agent refuses; remove it with -Remove first"
    }

    $policy = [ordered]@{ execution_policy = $Mode.ToLowerInvariant() }
    if ($DisallowAdhocScripts) { $policy['allow_adhoc_scripts'] = $false }
    if ($keys.Count -gt 0) { $policy['script_signing_public_keys'] = @($keys) }
    if ($ConstrainedLanguage) { $policy['sandbox_constrained_language'] = $true }
    if ($DisallowRemoteDesktop) { $policy['allow_remote_desktop'] = $false }
    $json = ($policy | ConvertTo-Json -Depth 4) + "`n"

    # The agent refuses a policy below a directory somebody else could swap.
    $parentProblem = Get-ParentProblem -Target $dir
    if ($parentProblem) {
        throw "$parentProblem, which the agent refuses above a policy file; fix its permissions or choose another -Path"
    }
    if (-not (Test-Path -LiteralPath $dir)) {
        New-PolicyDirectory -Target $dir
        Log "created $dir with access for SYSTEM and Administrators only"
    }
    # Someone who can write to the directory can swap the new file for their own
    # between the checks below and the replace, and the script would then make
    # that file look trusted. So it does not write into such a directory, one
    # that somebody created a moment ago included.
    $dirProblem = Get-PolicyProblem -Target $dir
    if ($dirProblem) {
        throw "$dir is $dirProblem, so the policy file could be swapped while it is written; run the agent installer (it restricts that directory) or fix the permissions, then run this again"
    }

    # Same directory as the target so the final step is a rename on one volume.
    $tmp = Join-Path $dir ('policy.' + [Guid]::NewGuid().ToString('N') + '.tmp')
    [IO.File]::WriteAllText($tmp, $json, (New-Object Text.UTF8Encoding($false)))
    Set-PolicyAcl -Target $tmp -IsDirectory $false
    $problem = Get-PolicyProblem -Target $tmp
    if ($problem) { throw "the new file would be $problem, which the agent refuses" }

    if ($existing) {
        # Replace keeps the replaced file's permissions, so make those safe first.
        try {
            Set-PolicyAcl -Target $Path -IsDirectory $false
        } catch {
            throw "cannot restrict the existing $Path ($($_.Exception.Message)); remove it with -Remove, or take ownership of it, and run this again"
        }
        # PowerShell binds $null to an empty string for this overload.
        # Pass a real null string to request no backup file.
        [IO.File]::Replace($tmp, $Path, [System.Management.Automation.Language.NullString]::Value)
    } else {
        [IO.File]::Move($tmp, $Path)
    }
    $tmp = $null
    Set-PolicyAcl -Target $Path -IsDirectory $false
    $problem = Get-PolicyProblem -Target $Path
    if ($problem) { throw "the policy file is $problem, which the agent refuses" }

    Log "wrote the policy (execution_policy: $($policy['execution_policy']))"
    Write-Host $json
    if (($Mode -eq 'signed_elevated_only' -or $DisallowAdhocScripts) -and $keys.Count -eq 0) {
        Log 'NOTE: no -ScriptSigningPublicKey given. Unless the service is started with a key'
        Log '(-script-signing-public-key or RMM_SCRIPT_SIGNING_PUBLIC_KEY), no signed script will run.'
    }
    Log 'The agent re-reads the file on every job; no restart is needed.'
} catch {
    Log "ERROR: $($_.Exception.Message)"
    exit 1
} finally {
    if ($tmp -and (Test-Path -LiteralPath $tmp)) { Remove-Item -LiteralPath $tmp -Force -ErrorAction SilentlyContinue }
}
exit 0
