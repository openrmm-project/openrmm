# Verify scripts/set-local-policy.ps1 writes a policy file the agent accepts:
# UTF-8 without a byte order mark, only fields the agent knows, owned and
# writable only by SYSTEM and Administrators, replaced in one step, with bad
# input refused before anything is written. Needs an elevated session, as the
# script does. Uses a directory of its own, never the real agent directory. It is
# in ProgramData because the script, as the agent, refuses one below a folder that
# belongs to a person, which the temporary folder of a user is.
$ErrorActionPreference = 'Stop'
$script = Join-Path $PSScriptRoot 'set-local-policy.ps1'
$users = 'S-1-5-32-545'
$system = 'S-1-5-18'
$admins = 'S-1-5-32-544'
$known = @('execution_policy', 'allow_adhoc_scripts', 'script_signing_public_keys', 'sandbox_constrained_language', 'allow_remote_desktop')

function Get-Grantees([string]$Target) {
    @((Get-Acl -LiteralPath $Target).Access |
        Where-Object { $_.AccessControlType -eq 'Allow' } |
        ForEach-Object { $_.IdentityReference.Translate([Security.Principal.SecurityIdentifier]).Value })
}
function Assert-OnlyPrivileged([string]$Target) {
    foreach ($sid in (Get-Grantees $Target)) {
        if (@($system, $admins) -notcontains $sid) { throw "$Target grants access to $sid" }
    }
    $owner = (Get-Acl -LiteralPath $Target).GetOwner([Security.Principal.SecurityIdentifier]).Value
    if (@($system, $admins) -notcontains $owner) { throw "$Target is owned by $owner" }
}
function Invoke-Policy([hashtable]$Params) {
    & $script @Params *>&1 | Out-Null
    return $LASTEXITCODE
}
function Assert-Equal($Actual, $Expected, [string]$What) {
    if ($Actual -ne $Expected) { throw "$What : expected '$Expected', got '$Actual'" }
}

$keyA = [Convert]::ToBase64String([byte[]](1..32))
$keyB = -join ((33..64) | ForEach-Object { '{0:x2}' -f $_ })

$dir = Join-Path $Env:ProgramData ('rmm-policy-' + [Guid]::NewGuid())
$path = Join-Path $dir 'policy.json'
try {
    # A fresh machine: the directory does not exist yet.
    Assert-Equal (Invoke-Policy @{
        Mode = 'sandbox_only'; DisallowAdhocScripts = $true; ConstrainedLanguage = $true; DisallowRemoteDesktop = $true
        ScriptSigningPublicKey = @("$keyA,$keyB", $keyA); Path = $path }) 0 'first write exit code'
    Assert-OnlyPrivileged $dir
    Assert-OnlyPrivileged $path
    $bytes = [IO.File]::ReadAllBytes($path)
    if ($bytes[0] -eq 0xEF) { throw 'the policy file starts with a byte order mark; the agent rejects it' }
    $policy = [Text.Encoding]::UTF8.GetString($bytes) | ConvertFrom-Json
    Assert-Equal $policy.execution_policy 'sandbox_only' 'execution_policy'
    Assert-Equal $policy.allow_adhoc_scripts $false 'allow_adhoc_scripts'
    Assert-Equal $policy.sandbox_constrained_language $true 'sandbox_constrained_language'
    Assert-Equal $policy.allow_remote_desktop $false 'allow_remote_desktop'
    Assert-Equal @($policy.script_signing_public_keys).Count 2 'trusted keys (the duplicate is dropped)'
    foreach ($name in $policy.PSObject.Properties.Name) {
        if ($known -notcontains $name) { throw "unknown field ${name}: the agent rejects the whole file" }
    }
    Assert-Equal @(Get-ChildItem -LiteralPath $dir -Filter '*.tmp').Count 0 'temporary files left behind'

    # A file a user could change, as left by copying one in by hand: replaced,
    # and its permissions made safe.
    $acl = Get-Acl -LiteralPath $path
    $acl.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule(
        (New-Object Security.Principal.SecurityIdentifier($users)), 'Modify', 'Allow')))
    Set-Acl -LiteralPath $path -AclObject $acl
    if ((Get-Grantees $path) -notcontains $users) { throw 'Setup: the file should start writable by Users' }
    Assert-Equal (Invoke-Policy @{ Mode = 'read_only'; Path = $path }) 0 'replace exit code'
    Assert-OnlyPrivileged $path
    $policy = Get-Content -LiteralPath $path -Raw | ConvertFrom-Json
    Assert-Equal $policy.execution_policy 'read_only' 'replaced execution_policy'
    Assert-Equal @($policy.PSObject.Properties.Name).Count 1 'a plain policy carries only its mode'

    # Bad input is refused and writes nothing.
    $before = Get-Content -LiteralPath $path -Raw
    Assert-Equal (Invoke-Policy @{ Mode = 'read_only'; ScriptSigningPublicKey = 'not-a-key'; Path = $path }) 1 'bad key exit code'
    $refused = $false
    try { Invoke-Policy @{ Mode = 'everything'; Path = $path } | Out-Null } catch { $refused = $true }
    if (-not $refused) { throw 'an unknown execution policy was accepted' }
    Assert-Equal (Get-Content -LiteralPath $path -Raw) $before 'file after refused input'
    Assert-Equal @(Get-ChildItem -LiteralPath $dir -Filter '*.tmp').Count 0 'temporary files after a refusal'
    Assert-Equal (Invoke-Policy @{ Mode = 'read_only'; Path = 'policy.json' }) 1 'relative path exit code'

    # A directory ordinary users can write to is refused, and nothing is written.
    $weak = Join-Path $dir 'weak'
    New-Item -ItemType Directory -Path $weak | Out-Null
    $acl = Get-Acl -LiteralPath $weak
    $acl.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule(
        (New-Object Security.Principal.SecurityIdentifier($users)), 'Modify', 'ContainerInherit, ObjectInherit', 'None', 'Allow')))
    Set-Acl -LiteralPath $weak -AclObject $acl
    $weakPolicy = Join-Path $weak 'policy.json'
    Assert-Equal (Invoke-Policy @{ Mode = 'read_only'; Path = $weakPolicy }) 1 'weak directory exit code'
    if (Test-Path -LiteralPath $weakPolicy) { throw 'a policy file was written into a directory Users can write to' }
    Assert-Equal @(Get-ChildItem -LiteralPath $weak -Filter '*.tmp').Count 0 'temporary files in the refused directory'

    # So is one where they may only delete what it holds, given as a generic right
    # or by its own name, and one that is a link to somewhere else.
    function Assert-RefusedDirectory([string]$Target, [string]$What) {
        $file = Join-Path $Target 'policy.json'
        Assert-Equal (Invoke-Policy @{ Mode = 'read_only'; Path = $file }) 1 "$What exit code"
        if (Test-Path -LiteralPath $file) { throw "a policy file was written into $What" }
    }
    foreach ($entry in @('0x40', 'GA')) {
        $open = Join-Path $dir ('open-' + $entry)
        New-Item -ItemType Directory -Path $open | Out-Null
        $acl = Get-Acl -LiteralPath $open
        $acl.SetSecurityDescriptorSddlForm("O:BAG:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;;$entry;;;BU)")
        Set-Acl -LiteralPath $open -AclObject $acl
        Assert-RefusedDirectory $open "a directory Users hold $entry on"
    }
    $real = Join-Path $dir 'real'
    New-Item -ItemType Directory -Path $real | Out-Null
    $link = Join-Path $dir 'link'
    New-Item -ItemType Junction -Path $link -Target $real | Out-Null
    Assert-RefusedDirectory $link 'a junction'

    # One below a directory where they may replace what it holds is refused too,
    # and nothing is created there. Being able to add folders is no reason.
    foreach ($entry in @(@{ Rights = '0x40'; Code = 1 }, @{ Rights = 'WD'; Code = 1 }, @{ Rights = '0x6'; Code = 0 })) {
        $above = Join-Path $dir ('above-' + $entry.Rights)
        New-Item -ItemType Directory -Path $above | Out-Null
        $acl = Get-Acl -LiteralPath $above
        $acl.SetSecurityDescriptorSddlForm("O:BAG:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;;$($entry.Rights);;;BU)")
        Set-Acl -LiteralPath $above -AclObject $acl
        $below = Join-Path $above 'new\agent'
        Assert-Equal (Invoke-Policy @{ Mode = 'read_only'; Path = (Join-Path $below 'policy.json') }) $entry.Code "directory below one with $($entry.Rights)"
        Assert-Equal (Test-Path -LiteralPath $below) ($entry.Code -eq 0) "what was created below one with $($entry.Rights)"
        if ($entry.Code -eq 0) {
            Assert-OnlyPrivileged (Split-Path -Parent $below)
            Assert-OnlyPrivileged $below
        }
    }

    # The legitimate case: an existing directory of theirs alone, whose entries
    # for others apply only to what is created below it.
    $closed = Join-Path $dir 'closed'
    New-Item -ItemType Directory -Path $closed | Out-Null
    $acl = Get-Acl -LiteralPath $closed
    $acl.SetSecurityDescriptorSddlForm('O:BAG:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICIIO;FA;;;CO)')
    Set-Acl -LiteralPath $closed -AclObject $acl
    $closedPolicy = Join-Path $closed 'policy.json'
    Assert-Equal (Invoke-Policy @{ Mode = 'read_only'; Path = $closedPolicy }) 0 'existing closed directory exit code'
    Assert-OnlyPrivileged $closedPolicy

    # Removing it, twice: the second finds nothing and still succeeds.
    Assert-Equal (Invoke-Policy @{ Remove = $true; Path = $path }) 0 'remove exit code'
    if (Test-Path -LiteralPath $path) { throw 'the policy file is still there after -Remove' }
    Assert-Equal (Invoke-Policy @{ Remove = $true; Path = $path }) 0 'second remove exit code'

    Write-Host 'Local policy script checks passed.'
} finally {
    Remove-Item -Recurse -Force -ErrorAction SilentlyContinue $dir
}
