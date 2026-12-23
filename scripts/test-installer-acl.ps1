# Verify that the installer's directory ACL leaves standard users no access to
# the agent directory or to a state file that already exists in it. state.json
# holds the agent's bearer token, so read access is impersonation of the device.
# Loads Set-AgentDirectoryAcl from the installer without running the installer.
$ErrorActionPreference = 'Stop'
$installer = Join-Path $PSScriptRoot '../deploy/public/install.ps1'
$tokens = $null
$errors = $null
$ast = [System.Management.Automation.Language.Parser]::ParseFile(
    (Resolve-Path $installer), [ref]$tokens, [ref]$errors)
if ($errors.Count) { throw "Installer has $($errors.Count) parse error(s)" }
function Get-InstallerFunctionText([string]$Name) {
    $found = @($ast.FindAll({ param($node)
        $node -is [System.Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -eq $Name
    }, $true))
    if ($found.Count -ne 1) { throw "Expected one $Name helper" }
    return $found[0].Extent.Text
}
. ([scriptblock]::Create((Get-InstallerFunctionText 'Set-AgentDirectoryAcl')))
. ([scriptblock]::Create((Get-InstallerFunctionText 'Get-AgentPolicyFileProblem')))
. ([scriptblock]::Create((Get-InstallerFunctionText 'Get-KeptServiceOptions')))
. ([scriptblock]::Create((Get-InstallerFunctionText 'Assert-NoPolicyInServiceEnvironment')))

# A reinstall keeps the options that hold the endpoint's own policy, in every
# form a service command line may have them, and adds none that were not there.
$exe = '"C:\ProgramData\rmm-agent\rmm-agent.exe" "-server" "wss://rmm.example.com/ws/agent"'
foreach ($case in @(
    @{ Line = $exe; Want = '' },
    @{ Line = "$exe `"-policy-file`" `"C:\End point\policy.json`" `"-health-file`" `"C:\x`""; Want = '-policy-file|C:\End point\policy.json' },
    @{ Line = "$exe -policy-file C:\p.json -script-signing-public-key AAAA+/=,BBBB"; Want = '-policy-file|C:\p.json|-script-signing-public-key|AAAA+/=,BBBB' },
    @{ Line = "$exe --policy-file=C:\p.json"; Want = '-policy-file|C:\p.json' })) {
    $got = @(Get-KeptServiceOptions $case.Line) -join '|'
    if ($got -ne $case.Want) { throw "Kept options of $($case.Line): expected '$($case.Want)', got '$got'" }
}
$unreadable = $false
try { Get-KeptServiceOptions "$exe -policy-file" | Out-Null } catch { $unreadable = $true }
if (-not $unreadable) { throw 'An option without a value was dropped without a word' }

# The policy in the service's environment stops the install; other variables do not.
Assert-NoPolicyInServiceEnvironment $null
Assert-NoPolicyInServiceEnvironment @('HTTPS_PROXY=http://proxy:3128', 'X=RMM_POLICY_FILE')
foreach ($entry in @('RMM_POLICY_FILE=C:\p.json', 'rmm_script_signing_public_key=AAAA')) {
    $stopped = $false
    try { Assert-NoPolicyInServiceEnvironment @('A=1', $entry) } catch { $stopped = $true }
    if (-not $stopped) { throw "The installer would drop $entry" }
}

$users = New-Object Security.Principal.SecurityIdentifier('S-1-5-32-545')
$system = New-Object Security.Principal.SecurityIdentifier('S-1-5-18')
$admins = New-Object Security.Principal.SecurityIdentifier('S-1-5-32-544')
function Get-Grantees([string]$Path) {
    @((Get-Acl -Path $Path).Access |
        Where-Object { $_.AccessControlType -eq 'Allow' } |
        ForEach-Object { $_.IdentityReference.Translate([Security.Principal.SecurityIdentifier]).Value })
}

$dir = Join-Path ([IO.Path]::GetTempPath()) ("rmm-acl-" + [guid]::NewGuid())
New-Item -ItemType Directory -Path $dir | Out-Null
try {
    # An endpoint installed by an older installer: Users may read, inherited.
    $acl = Get-Acl -Path $dir
    $inherit = [Security.AccessControl.InheritanceFlags]'ContainerInherit, ObjectInherit'
    $acl.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule(
        $users, 'ReadAndExecute', $inherit, 'None', 'Allow')))
    Set-Acl -Path $dir -AclObject $acl
    $state = Join-Path $dir 'state.json'
    Set-Content -Path $state -Value '{"agent_token":"x"}'
    if ((Get-Grantees $state) -notcontains $users.Value) { throw 'Setup: state.json should start readable by Users' }

    Set-AgentDirectoryAcl -Path $dir 3>$null

    foreach ($path in @($dir, $state)) {
        $grantees = Get-Grantees $path
        if ($grantees -contains $users.Value) { throw "$path is still readable by BUILTIN\Users" }
        if ($grantees -notcontains $system.Value) { throw "$path lost SYSTEM access" }
    }
    # A policy file the agent would refuse is reported, one it accepts is not.
    $policy = Join-Path $dir 'policy.json'
    if (Get-AgentPolicyFileProblem -Path $policy) { throw 'Setup: no policy file exists yet' }
    Set-Content -Path $policy -Value '{"execution_policy":"read_only"}'
    $acl = Get-Acl -LiteralPath $policy
    $acl.SetAccessRuleProtection($true, $false)
    foreach ($rule in @($acl.Access)) { [void]$acl.RemoveAccessRule($rule) }
    foreach ($sid in @($system, $admins)) {
        $acl.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule($sid, 'FullControl', 'Allow')))
    }
    Set-Acl -LiteralPath $policy -AclObject $acl
    try {
        $owned = Get-Acl -LiteralPath $policy
        $owned.SetOwner($admins)
        Set-Acl -LiteralPath $policy -AclObject $owned
    } catch {
        Write-Host "Policy owner check skipped: could not set the owner ($($_.Exception.Message))"
    }
    $owner = (Get-Acl -LiteralPath $policy).GetOwner([Security.Principal.SecurityIdentifier]).Value
    if (@($system.Value, $admins.Value) -contains $owner) {
        if (Get-AgentPolicyFileProblem -Path $policy) { throw 'An administrator-owned policy file was reported as a problem' }
    }
    $acl = Get-Acl -LiteralPath $policy
    $acl.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule($users, 'Modify', 'Allow')))
    Set-Acl -LiteralPath $policy -AclObject $acl
    $problem = Get-AgentPolicyFileProblem -Path $policy
    if (-not $problem) { throw 'A policy file writable by Users was not reported' }
    if ($problem -notlike "*$($users.Value)*" -and $problem -notlike 'owned by*') { throw "Unexpected policy problem: $problem" }
    Write-Host 'Agent directory ACL checks passed.'
} finally {
    Remove-Item -Recurse -Force -ErrorAction SilentlyContinue $dir
}
