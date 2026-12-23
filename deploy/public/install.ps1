# OpenRMM agent installer (Windows, run as Administrator).
param(
    [string]$Server,
    [string]$Token,
    [string]$Site,
    [string]$UpdatePublicKey,
    [switch]$RequireTls,
    [switch]$LabMode,
    [switch]$ResetIdentity,
    [switch]$DefenderExclusion
)

$ErrorActionPreference = 'Stop'
if (-not $Server) { $Server = Read-Host 'Server URL (https://rmm.example.com)' }
if (-not $Token) { $Token = Read-Host 'Enrollment token' }
if (-not $Server) { throw 'Server is required' }
if (-not $Token) { throw 'Token is required' }
$Server = $Server.TrimEnd('/')
if ($RequireTls -and $Server -notlike 'https://*') { throw '-RequireTls needs an HTTPS server URL' }
if (-not $LabMode) {
    if ($Server -notlike 'https://*') { throw 'Production install requires HTTPS; use -LabMode only in an isolated lab' }
    if (-not $UpdatePublicKey) { throw 'Production install requires -UpdatePublicKey' }
}

$isAdmin = ([Security.Principal.WindowsPrincipal] [Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole(
    [Security.Principal.WindowsBuiltinRole]::Administrator)
if (-not $isAdmin) { throw 'Run this in an elevated PowerShell (Run as Administrator).' }
# Ed25519 signature verification runs in-process via this small managed verifier
# (no OpenSSL, so there is nothing extra to install or patch on every endpoint).
# It is embedded in this trusted script — independent of the untrusted download,
# so the agent binary never self-verifies. The implementation is cross-checked
# against Go's crypto/ed25519 in CI; the startup self-test below fails the install
# closed if the verifier ever accepts a bad or rejects a good signature.
$edCs = @'
using System;
using System.Numerics;
using System.Security.Cryptography;

public static class RmmEd25519 {
    static readonly BigInteger P = BigInteger.Pow(2, 255) - 19;
    static readonly BigInteger L = BigInteger.Pow(2, 252) + BigInteger.Parse("27742317777372353535851937790883648493");
    static BigInteger Mod(BigInteger a) { BigInteger r = a % P; if (r.Sign < 0) r += P; return r; }
    static BigInteger ModL(BigInteger a) { BigInteger r = a % L; if (r.Sign < 0) r += L; return r; }
    static BigInteger Inv(BigInteger x) { return BigInteger.ModPow(Mod(x), P - 2, P); }
    static readonly BigInteger D = Mod(-121665 * Inv(121666));
    static readonly BigInteger I = BigInteger.ModPow(BigInteger.Parse("2"), (P - 1) / 4, P);
    static readonly BigInteger By = Mod(4 * Inv(5));
    static readonly BigInteger Bx = RecoverX(By, 0).Value;
    static readonly BigInteger[] B = new BigInteger[] { Bx, By, BigInteger.One, Mod(Bx * By) };

    static BigInteger? RecoverX(BigInteger y, int sign) {
        if (y >= P) return null;
        BigInteger y2 = Mod(y * y);
        BigInteger x2 = Mod((y2 - 1) * Inv(Mod(D * y2 + 1)));
        if (x2 == 0) { if (sign != 0) return null; return BigInteger.Zero; }
        BigInteger x = BigInteger.ModPow(x2, (P + 3) / 8, P);
        if (Mod(x * x - x2) != 0) x = Mod(x * I);
        if (Mod(x * x - x2) != 0) return null;
        if (((int)(x & 1)) != sign) x = P - x;
        return x;
    }
    static BigInteger[] Add(BigInteger[] p1, BigInteger[] p2) {
        BigInteger a = Mod((p1[1] - p1[0]) * (p2[1] - p2[0]));
        BigInteger b = Mod((p1[1] + p1[0]) * (p2[1] + p2[0]));
        BigInteger c = Mod(p1[3] * 2 * D * p2[3]);
        BigInteger dd = Mod(p1[2] * 2 * p2[2]);
        BigInteger e = b - a, f = dd - c, g = dd + c, h = b + a;
        return new BigInteger[] { Mod(e * f), Mod(g * h), Mod(f * g), Mod(e * h) };
    }
    static BigInteger[] Mul(BigInteger s, BigInteger[] pt) {
        BigInteger[] q = new BigInteger[] { BigInteger.Zero, BigInteger.One, BigInteger.One, BigInteger.Zero };
        BigInteger[] p = pt;
        while (s > 0) {
            if ((s & 1) == 1) q = Add(q, p);
            p = Add(p, p);
            s >>= 1;
        }
        return q;
    }
    static byte[] To32LE(BigInteger n) {
        byte[] a = n.ToByteArray();
        byte[] r = new byte[32];
        int len = Math.Min(a.Length, 32);
        Array.Copy(a, r, len);
        return r;
    }
    static BigInteger IntLE(byte[] b) {
        byte[] a = new byte[b.Length + 1];
        Array.Copy(b, a, b.Length);
        return new BigInteger(a);
    }
    static byte[] Encode(BigInteger[] pt) {
        BigInteger zi = Inv(pt[2]);
        BigInteger x = Mod(pt[0] * zi);
        BigInteger y = Mod(pt[1] * zi);
        byte[] enc = To32LE(y);
        enc[31] |= (byte)(((int)(x & 1)) << 7);
        return enc;
    }
    static bool CtEquals(byte[] a, byte[] b) {
        if (a.Length != b.Length) return false;
        int diff = 0;
        for (int i = 0; i < a.Length; i++) diff |= a[i] ^ b[i];
        return diff == 0;
    }
    public static bool Verify(byte[] pub, byte[] msg, byte[] sig) {
        if (pub == null || pub.Length != 32) return false;
        if (sig == null || sig.Length != 64) return false;
        byte[] pk = (byte[])pub.Clone();
        int aSign = (pk[31] >> 7) & 1;
        pk[31] &= 0x7f;
        BigInteger ay = IntLE(pk);
        BigInteger? ax = RecoverX(ay, aSign);
        if (ax == null) return false;
        BigInteger[] A = new BigInteger[] { ax.Value, ay, BigInteger.One, Mod(ax.Value * ay) };

        byte[] Rraw = new byte[32]; Array.Copy(sig, 0, Rraw, 0, 32);
        byte[] Sraw = new byte[32]; Array.Copy(sig, 32, Sraw, 0, 32);
        BigInteger S = IntLE(Sraw);
        if (S >= L) return false;

        byte[] hin = new byte[64 + msg.Length];
        Array.Copy(Rraw, 0, hin, 0, 32);
        Array.Copy(pub, 0, hin, 32, 32);
        Array.Copy(msg, 0, hin, 64, msg.Length);
        byte[] hh;
        using (var sha = SHA512.Create()) hh = sha.ComputeHash(hin);
        BigInteger k = ModL(IntLE(hh));

        BigInteger[] sB = Mul(S, B);
        BigInteger[] kA = Mul(k, A);
        BigInteger[] negkA = new BigInteger[] { Mod(-kA[0]), kA[1], kA[2], Mod(-kA[3]) };
        BigInteger[] Rcheck = Add(sB, negkA);
        return CtEquals(Encode(Rcheck), Rraw);
    }
}
'@
$edArgs = @{ TypeDefinition = $edCs; Language = 'CSharp' }
if ($PSVersionTable.PSEdition -ne 'Core') {
    # Windows PowerShell 5.1 (.NET Framework) must be told to reference System.Numerics;
    # PowerShell 7 (.NET) references BigInteger by default.
    Add-Type -AssemblyName System.Numerics
    $edArgs['ReferencedAssemblies'] = @('System.Numerics')
}
Add-Type @edArgs

function ConvertFrom-HexString([string]$h) {
    $b = New-Object byte[] ($h.Length / 2)
    for ($i = 0; $i -lt $b.Length; $i++) { $b[$i] = [Convert]::ToByte($h.Substring($i * 2, 2), 16) }
    return , $b
}
# Fail-closed self-test: RFC 8032 test vector 1 (empty message) must verify, and a
# single-bit-flipped copy must be rejected. Guards against a broken verifier.
$stPub = ConvertFrom-HexString 'd75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a'
$stSig = ConvertFrom-HexString 'e5564300c360ac729086e2cc806e828a84877f1eb8e5d974d873e065224901555fb8821590a33bacc61e39701cf9b46bd25bf5f0595bbe24655141438e7a100b'
$stMsg = New-Object byte[] 0
if (-not [RmmEd25519]::Verify($stPub, $stMsg, $stSig)) {
    throw 'Ed25519 self-test failed: a valid RFC 8032 signature was rejected. Aborting for safety.'
}
$stBad = [byte[]]$stSig.Clone(); $stBad[0] = $stBad[0] -bxor 1
if ([RmmEd25519]::Verify($stPub, $stMsg, $stBad)) {
    throw 'Ed25519 self-test failed: a tampered signature was accepted. Aborting for safety.'
}

# -UpdatePublicKey may carry several trusted keys separated by commas, semicolons
# or whitespace. During a key rotation the operator pins the new key alongside the
# old one; a signature is accepted if it verifies under any pinned key, so the
# fleet converges without a reinstall.
$publicKeys = @()
if ($UpdatePublicKey) {
    $publicKeys = @($UpdatePublicKey -split '[,;\s]+' | Where-Object { $_ })
}

$Dir = Join-Path $Env:ProgramData 'rmm-agent'
$Exe = Join-Path $Dir 'rmm-agent.exe'
$State = Join-Path $Dir 'state.json'
$Health = Join-Path $Dir 'health.json'
$Backup = "$Exe.install-old"
$SignaturePath = "$Exe.sig"
$SignatureBackup = "$SignaturePath.install-old"
$StateBackup = "$State.install-old"
$OutboxBackup = "$State.outbox.install-old"
# Which server the enrolment in state.json belongs to. The state itself does not
# say, and a computer moved to another console otherwise keeps the first one's
# credentials (see the check before the transaction).
$ServerFile = Join-Path $Dir 'server'
$ServerFileBackup = "$ServerFile.install-old"
$AgentLog = Join-Path $Dir 'agent.log'
$Arch = if ([System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture -eq 'Arm64') { 'arm64' } else { 'amd64' }
$Bin = "rmm-agent-windows-$Arch.exe"
$Ws = $Server -replace '^https', 'wss' -replace '^http', 'ws'
$transactionStarted = $false
$swapped = $false
$committed = $false
$hadOld = $false
$hadState = $false
$hadServerFile = $false
$enrolledNow = $false
$agentLogStart = 0
$hadOutbox = $false
$serviceExisted = $false
$serviceInstalledByThisRun = $false
$oldServicePath = $null
$TempDir = $null

# The server an existing enrolment belongs to: what this installer recorded, or,
# for an agent installed before it recorded one, the -server argument in the
# service's command line.
function Get-PreviousServer($Service) {
    if (Test-Path $ServerFile) { return (Get-Content -TotalCount 1 $ServerFile).Trim() }
    if ($Service -and $Service.PathName -match '(?:^|\s)"?-server"?\s+"?([^"\s]+)') { return $Matches[1] }
    return $null
}

# The local policy and the script signing keys are the endpoint administrator's
# (docs/26), not this command's. When they are given as options of the service
# they live only in its command line, which this installer replaces: it reads
# them first and writes them back. Dropping them without a word would leave the
# endpoint accepting what its administrator had refused.
function Get-KeptServiceOptions([string]$PathName) {
    $kept = @()
    foreach ($option in @('-policy-file', '-script-signing-public-key')) {
        if (-not $PathName -or -not $PathName.Contains($option)) { continue }
        $pattern = '(?:^|\s)"?-?' + [regex]::Escape($option) + '(?:"?\s+|=)(?:"([^"]+)"|([^"\s]+))'
        $m = [regex]::Match($PathName, $pattern)
        $value = if ($m.Groups[1].Success) { $m.Groups[1].Value } else { $m.Groups[2].Value }
        if (-not $m.Success -or -not $value -or $value.StartsWith('-')) {
            throw "The rmm-agent service sets $option in a form this installer cannot read. Nothing was changed. Correct or remove it (sc.exe qc rmm-agent shows it), then run this command again."
        }
        $kept += @($option, $value)
    }
    return $kept
}

# Given as environment variables of the service they would be lost with it.
# $Environment is the service's own list of NAME=value, not the computer's.
function Assert-NoPolicyInServiceEnvironment([string[]]$Environment) {
    $options = @{ RMM_POLICY_FILE = '-policy-file'; RMM_SCRIPT_SIGNING_PUBLIC_KEY = '-script-signing-public-key' }
    foreach ($entry in $Environment) {
        $name = ($entry -split '=', 2)[0].Trim()
        if ($options.ContainsKey($name)) {
            throw "The rmm-agent service sets the variable $name, which this installer would remove with the service. Nothing was changed. Give the service the option $($options[$name]) instead, or set the variable for the whole computer, then run this command again."
        }
    }
}

# What the agent wrote to agent.log while this installer waited, so a failed
# install names its reason. The agent holds the file open, hence the sharing.
function Show-AgentLog {
    if (-not (Test-Path $AgentLog)) { return }
    try {
        $stream = [System.IO.File]::Open($AgentLog, 'Open', 'Read', 'ReadWrite')
        try {
            if ($agentLogStart -lt $stream.Length) { [void]$stream.Seek($agentLogStart, 'Begin') }
            $text = (New-Object System.IO.StreamReader($stream)).ReadToEnd()
        } finally { $stream.Dispose() }
    } catch { return }
    $lines = @($text -split "`r?`n" | Where-Object { $_ }) | Select-Object -Last 20
    if ($lines.Count -eq 0) { return }
    Write-Host "The agent's last messages:"
    foreach ($line in $lines) { Write-Host "  | $line" }
}

function Invoke-Agent {
    param([Parameter(ValueFromRemainingArguments = $true)][string[]]$AgentArgs)
    $previous = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    try {
        & $Exe @AgentArgs 2>&1 | ForEach-Object { Write-Host "  $_" }
        return $LASTEXITCODE
    } finally {
        $ErrorActionPreference = $previous
    }
}

# Windows lists installed software from the Uninstall registry keys, and nothing
# else. Registering a service leaves no entry, so the agent was invisible in
# Programs and Features, to inventory tools and to whoever has to audit the
# endpoint. The entry is not a security boundary either way: a local admin can
# stop the service regardless, so hiding it buys friction, not protection.
$UninstallKey = 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\OpenRMMAgent'

# A directory under C:\ProgramData inherits an ACL that lets standard users
# create things, and whoever creates a folder there owns it with full control.
# A user who pre-creates C:\ProgramData\rmm-agent therefore controls the
# directory a SYSTEM service runs from — and the one an administrator runs
# uninstall.ps1 out of. Inheritance is broken and the ACL written explicitly,
# which also strips whatever a squatter granted itself. Well-known SIDs, not
# names: "Administrators" is localised.
#
# Standard users get nothing. state.json holds the agent's bearer token and the
# outboxes hold undelivered job output; read access to them is enough to
# impersonate this device to the server. Nothing that runs as a user needs the
# directory: the agent, its jobs and the remote-desktop sidecar all run as
# SYSTEM. The agent re-applies the same ACL on every start (statedir_windows.go),
# because self-updates never run this script again.
function Set-AgentDirectoryAcl {
    param([string]$Path)
    $system = New-Object Security.Principal.SecurityIdentifier(
        [Security.Principal.WellKnownSidType]::LocalSystemSid, $null)
    $admins = New-Object Security.Principal.SecurityIdentifier(
        [Security.Principal.WellKnownSidType]::BuiltinAdministratorsSid, $null)

    $acl = Get-Acl -Path $Path
    $acl.SetAccessRuleProtection($true, $false)   # break inheritance, keep nothing
    foreach ($rule in @($acl.Access)) { [void]$acl.RemoveAccessRule($rule) }
    $inherit = [Security.AccessControl.InheritanceFlags]'ContainerInherit, ObjectInherit'
    $none = [Security.AccessControl.PropagationFlags]::None
    foreach ($grant in @(@($system, 'FullControl'), @($admins, 'FullControl'))) {
        $acl.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule(
            $grant[0], $grant[1], $inherit, $none, [Security.AccessControl.AccessControlType]::Allow)))
    }
    Set-Acl -Path $Path -AclObject $acl

    # Ownership carries an implicit right to rewrite the ACL, so it cannot stay
    # with whoever created the directory. Taking it needs a privilege that is not
    # always enabled in the token, so it is attempted after the entries are
    # already restrictive and never fails the install on its own.
    try {
        $owner = Get-Acl -Path $Path
        $owner.SetOwner($admins)
        Set-Acl -Path $Path -AclObject $owner
    } catch {
        Write-Warning "Could not take ownership of ${Path}: $($_.Exception.Message)"
        Write-Warning 'Its permissions were restricted, but the previous owner may still change them.'
    }
}

# The agent refuses a local policy file it cannot trust: one whose owner is not
# SYSTEM, Administrators or TrustedInstaller, or that anyone else can write. It
# does not ignore it, it falls back to read_only until the file is recreated, so
# an existing policy.json that fails either test is worth saying so at install
# time (an ordinary user can create the directory and the file before the
# installer first runs). Returns $null when the file is absent or acceptable,
# otherwise what the agent would object to.
function Get-AgentPolicyFileProblem {
    param([string]$Path)
    if (-not (Test-Path -LiteralPath $Path)) { return $null }
    $trusted = @('S-1-5-18', 'S-1-5-32-544',
        'S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464')
    # As numbers: an entry may carry the generic rights (GENERIC_ALL 0x10000000,
    # GENERIC_WRITE 0x40000000), which FileSystemRights has no names for.
    $write = 0x10000000 -bor 0x40000000 -bor [int](
        [Security.AccessControl.FileSystemRights]::WriteData -bor
        [Security.AccessControl.FileSystemRights]::AppendData -bor
        [Security.AccessControl.FileSystemRights]::WriteExtendedAttributes -bor
        [Security.AccessControl.FileSystemRights]::WriteAttributes -bor
        [Security.AccessControl.FileSystemRights]::Delete -bor
        [Security.AccessControl.FileSystemRights]::ChangePermissions -bor
        [Security.AccessControl.FileSystemRights]::TakeOwnership)
    try {
        if ((Get-Item -LiteralPath $Path -Force).Attributes -band [IO.FileAttributes]::ReparsePoint) {
            return 'a link'
        }
        $acl = Get-Acl -LiteralPath $Path
        $owner = $acl.GetOwner([Security.Principal.SecurityIdentifier]).Value
        if ($trusted -notcontains $owner) { return "owned by $owner" }
        foreach ($rule in $acl.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier])) {
            if ($rule.AccessControlType -ne [Security.AccessControl.AccessControlType]::Allow) { continue }
            if (([int]$rule.FileSystemRights -band $write) -eq 0) { continue }
            if ($trusted -notcontains $rule.IdentityReference.Value) {
                return "writable by $($rule.IdentityReference.Value)"
            }
        }
    } catch {
        return "unreadable ($($_.Exception.Message))"
    }
    return $null
}

# The program a service runs, from its ImagePath: quoted ("C:\x y\a.exe" -args)
# or bare (C:\a.exe -args).
function Get-ServiceProgram([string]$PathName) {
    if (-not $PathName) { return $null }
    if ($PathName.StartsWith('"')) {
        $end = $PathName.IndexOf('"', 1)
        if ($end -gt 1) { return $PathName.Substring(1, $end - 1) }
        return $null
    }
    $m = [regex]::Match($PathName, '^(.+?\.exe)(\s|$)', 'IgnoreCase')
    if ($m.Success) { return $m.Groups[1].Value }
    return $PathName.Split(' ')[0]
}

function Test-OwnedAgentService([string]$PathName, [string]$ExpectedExe) {
    $program = Get-ServiceProgram $PathName
    if (-not $program -or -not [IO.Path]::IsPathRooted($program)) { return $false }
    return [string]::Equals([IO.Path]::GetFullPath($program), [IO.Path]::GetFullPath($ExpectedExe),
        [StringComparison]::OrdinalIgnoreCase)
}

# Deletes the rmm-agent service and waits until Windows has actually removed
# it. `sc.exe delete` only marks a service for deletion: while anything holds a
# handle to it — the Services console, Task Manager's Services tab — it stays
# registered with its program already gone. That leftover is what used to stop
# every later install with "Service exists but its executable is missing".
function Remove-AgentService {
    Stop-Service -Name 'rmm-agent' -Force -ErrorAction SilentlyContinue
    & sc.exe delete rmm-agent | Out-Null
    for ($i = 0; $i -lt 30; $i++) {
        if (-not (Get-CimInstance Win32_Service -Filter "Name='rmm-agent'" -ErrorAction SilentlyContinue)) { return $true }
        Start-Sleep -Seconds 1
    }
    return $false
}

function Restore-Install {
    Write-Warning 'Install failed; rolling back.'
    if ($serviceExisted) {
        Stop-Service -Name 'rmm-agent' -Force -ErrorAction SilentlyContinue
        $service = Get-Service -Name 'rmm-agent' -ErrorAction SilentlyContinue
        if ($service) { $service.WaitForStatus('Stopped', [TimeSpan]::FromSeconds(30)) }
    } elseif ($serviceInstalledByThisRun) {
        if (Test-Path $Exe) {
            Invoke-Agent -action stop | Out-Null
            Invoke-Agent -action uninstall | Out-Null
        }
        # The service this run created must not outlive the program it points
        # at, or the next install finds an orphan.
        if ((Get-CimInstance Win32_Service -Filter "Name='rmm-agent'" -ErrorAction SilentlyContinue) -and -not (Remove-AgentService)) {
            Write-Warning 'The rmm-agent service is marked for deletion but still registered. Close the Services console (or reboot) before installing again.'
        }
    }
    if (Test-Path $Backup) {
        Remove-Item -Force -ErrorAction SilentlyContinue $Exe
        Move-Item -Force $Backup $Exe
    } elseif (-not $hadOld -and $swapped) {
        Remove-Item -Force -ErrorAction SilentlyContinue $Exe
        # Nothing of this install survives, so neither should an entry from an
        # earlier attempt that would now point at a missing agent.
        Remove-Item -Path $UninstallKey -Recurse -Force -ErrorAction SilentlyContinue
    }
    Remove-Item -Force -ErrorAction SilentlyContinue $SignaturePath
    if (Test-Path $SignatureBackup) { Move-Item -Force $SignatureBackup $SignaturePath }
    if ($hadState) {
        Remove-Item -Force -ErrorAction SilentlyContinue $State
        Move-Item -Force $StateBackup $State
        Remove-Item -Force -ErrorAction SilentlyContinue $ServerFile
        if ($hadServerFile) { Move-Item -Force $ServerFileBackup $ServerFile }
    }
    if ($hadOutbox) {
        Remove-Item -Force -ErrorAction SilentlyContinue "$State.outbox"
        Move-Item -Force $OutboxBackup "$State.outbox"
    }
    if ($serviceExisted -and $hadOld -and (Test-Path $Exe)) {
        & sc.exe config rmm-agent binPath= $oldServicePath | Out-Null
        if ($LASTEXITCODE -ne 0) { Write-Warning 'Could not restore the previous service ImagePath' }
        Start-Service -Name 'rmm-agent' -ErrorAction SilentlyContinue
    }
}

function ConvertTo-ServiceCommand {
    param([string]$Executable, [string[]]$Arguments)
    $all = @($Executable) + $Arguments
    $quoted = foreach ($value in $all) {
        if ($value.Contains('"')) { throw 'Service arguments may not contain quotes' }
        '"' + $value + '"'
    }
    return $quoted -join ' '
}

function Get-Sha256Bytes([string]$Path) {
    $sha = [System.Security.Cryptography.SHA256]::Create()
    try {
        $fs = [IO.File]::OpenRead($Path)
        try { return $sha.ComputeHash($fs) } finally { $fs.Dispose() }
    } finally { $sha.Dispose() }
}
function Test-Ed25519AnyKey {
    param(
        [Parameter(Mandatory)][byte[]]$Digest,
        [Parameter(Mandatory)][byte[]]$Signature,
        [Parameter(Mandatory)][string[]]$Keys
    )
    foreach ($k in $Keys) {
        try { $rawKey = [Convert]::FromBase64String($k) } catch { throw 'Update public key is not valid base64' }
        if ($rawKey.Length -ne 32) { throw 'Update public key must contain 32 bytes' }
        if ([RmmEd25519]::Verify($rawKey, $Digest, $Signature)) { return $true }
    }
    return $false
}

try {
    New-Item -ItemType Directory -Force -Path $Dir | Out-Null
    # Before anything is written into it, and on every run: an upgrade of an
    # endpoint installed by an older installer is where the weak ACL gets fixed.
    Set-AgentDirectoryAcl -Path $Dir
    $PolicyFile = Join-Path $Dir 'policy.json'
    $policyProblem = Get-AgentPolicyFileProblem -Path $PolicyFile
    if ($policyProblem) {
        Write-Warning "The existing policy file $PolicyFile is $policyProblem."
        Write-Warning 'The agent treats a policy file that is not owned by SYSTEM or Administrators, or that anyone else can write, as unsafe: it stays in read_only mode (no scripts, terminal, file transfer or patch installs) until an administrator recreates the file, for example with scripts/set-local-policy.ps1.'
    }
    if (Test-Path $Backup) { throw "Unresolved installer backup exists at $Backup" }
    if (Test-Path $SignatureBackup) { throw "Unresolved signature backup exists at $SignatureBackup" }
    if (Test-Path $StateBackup) { throw "Unresolved state backup exists at $StateBackup" }
    if (Test-Path $OutboxBackup) { throw "Unresolved outbox backup exists at $OutboxBackup" }
    if (Test-Path "$Exe.update-pending") { throw 'A self-update transaction is still pending' }
    $TempDir = Join-Path $Dir ("install." + [Guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $TempDir | Out-Null
    $Candidate = Join-Path $TempDir $Bin
    $Manifest = Join-Path $TempDir 'SHA256SUMS'
    $SignatureText = Join-Path $TempDir 'SHA256SUMS.sig'
    $ArtifactSignatureText = Join-Path $TempDir "${Bin}.sig"

    [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
    Write-Host "Downloading and verifying $Bin..."
    Invoke-WebRequest -UseBasicParsing -Uri "$Server/dl/$Bin" -OutFile $Candidate
    Invoke-WebRequest -UseBasicParsing -Uri "$Server/dl/SHA256SUMS" -OutFile $Manifest
    $entries = @(Get-Content $Manifest | ForEach-Object {
        if ($_ -match '^([0-9a-fA-F]{64})\s+(.+)$' -and $Matches[2] -eq $Bin) { $Matches[1].ToLowerInvariant() }
    })
    if ($entries.Count -ne 1) { throw "Manifest does not contain exactly one entry for $Bin" }
    $actual = (Get-FileHash -Algorithm SHA256 $Candidate).Hash.ToLowerInvariant()
    if ($actual -ne $entries[0]) { throw "SHA-256 mismatch for $Bin" }

    if ($UpdatePublicKey) {
        Invoke-WebRequest -UseBasicParsing -Uri "$Server/dl/SHA256SUMS.sig" -OutFile $SignatureText
        $signatureFields = ((Get-Content -Raw $SignatureText).Trim() -split '\s+')
        if ($signatureFields.Count -ne 2 -or $signatureFields[0] -ne 'rmm-ed25519-sha256-v1') {
            throw 'Invalid SHA256SUMS signature format'
        }
        try {
            $rawSignature = [Convert]::FromBase64String($signatureFields[1])
        } catch {
            throw 'Signature is not valid base64'
        }
        if ($rawSignature.Length -ne 64) { throw 'Ed25519 signature must contain 64 bytes' }
        $manifestDigest = Get-Sha256Bytes $Manifest
        if (-not (Test-Ed25519AnyKey -Digest $manifestDigest -Signature $rawSignature -Keys $publicKeys)) {
            throw 'Ed25519 manifest signature verification failed (no pinned key matched)'
        }
        Invoke-WebRequest -UseBasicParsing -Uri "$Server/dl/${Bin}.sig" -OutFile $ArtifactSignatureText
        $artifactSignatureFields = ((Get-Content -Raw $ArtifactSignatureText).Trim() -split '\s+')
        if ($artifactSignatureFields.Count -ne 2 -or $artifactSignatureFields[0] -ne 'rmm-ed25519-sha256-v1') {
            throw 'Invalid artifact signature format'
        }
        try {
            $rawArtifactSignature = [Convert]::FromBase64String($artifactSignatureFields[1])
        } catch {
            throw 'Artifact signature is not valid base64'
        }
        if ($rawArtifactSignature.Length -ne 64) { throw 'Ed25519 artifact signature must contain 64 bytes' }
        $artifactDigest = Get-Sha256Bytes $Candidate
        if (-not (Test-Ed25519AnyKey -Digest $artifactDigest -Signature $rawArtifactSignature -Keys $publicKeys)) {
            throw 'Ed25519 artifact signature verification failed (no pinned key matched)'
        }
    } else {
        Write-Warning 'Lab mode without an update key verifies only the downloaded checksum manifest.'
    }

    if (Test-Path $Exe) {
        $currentVersion = (& $Exe -print-version).Trim()
        if ($LASTEXITCODE -ne 0 -or -not $currentVersion) { throw 'Installed agent version could not be read' }
        & $Candidate -check-upgrade-from $currentVersion
        if ($LASTEXITCODE -ne 0) { throw 'Refusing agent downgrade' }
        $hadOld = $true
    }

    # Only take over a service that points at this installer's own executable.
    # A service with the same name in another directory belongs to a different
    # installation, even if its program is currently missing.
    $existingService = Get-CimInstance Win32_Service -Filter "Name='rmm-agent'" -ErrorAction SilentlyContinue
    if ($existingService) {
        if (-not (Test-OwnedAgentService $existingService.PathName $Exe)) {
            throw "The rmm-agent service points outside $Dir. Remove that installation before continuing."
        }
        if (-not $hadOld) {
            Write-Warning 'Removing a leftover rmm-agent service whose executable is missing.'
            if (-not (Remove-AgentService)) {
                throw 'A leftover rmm-agent service is marked for deletion but still registered. Close the Services console and Task Manager (or reboot), then run the installer again.'
            }
            $existingService = $null
        }
    }

    # A computer enrolled with another console keeps that enrolment: the token is
    # only used when there is none. The agent would come up with the other
    # console's credentials, be refused, and the install would roll back without
    # saying why. Stop before changing anything, and say what to do.
    if (-not $ResetIdentity -and (Test-Path $State)) {
        $previous = Get-PreviousServer $existingService
        if ($previous -and $previous -ne "$Ws/ws/agent") {
            throw ("This computer already has an OpenRMM agent, enrolled with another server: $previous`n" +
                "Nothing was changed. Remove that agent first (Settings > Apps > OpenRMM Agent, or run " +
                "$Dir\uninstall.ps1 as Administrator), then run this command again.`n" +
                'Or add -ResetIdentity to this command to enrol the computer here as a new device.')
        }
    }

    $keptOptions = @()
    if ($existingService) {
        Assert-NoPolicyInServiceEnvironment (Get-ItemProperty -ErrorAction SilentlyContinue `
            -Path 'HKLM:\SYSTEM\CurrentControlSet\Services\rmm-agent' -Name 'Environment').Environment
        $keptOptions = @(Get-KeptServiceOptions $existingService.PathName)
    }
    if ($keptOptions.Count) { Write-Host "Keeping this computer's own local policy options." }

    Write-Host 'Installing agent transactionally...'
    $transactionStarted = $true
    if ($existingService) {
        $serviceExisted = $true
    }
    if ($hadOld) {
        if ($serviceExisted) {
            Stop-Service -Name 'rmm-agent' -Force
            (Get-Service -Name 'rmm-agent').WaitForStatus('Stopped', [TimeSpan]::FromSeconds(30))
            $oldServicePath = (Get-CimInstance Win32_Service -Filter "Name='rmm-agent'").PathName
        }
    }
    if (Test-Path $State) {
        Copy-Item $State $StateBackup
        $hadState = $true
        if (Test-Path $ServerFile) {
            Copy-Item $ServerFile $ServerFileBackup
            $hadServerFile = $true
        }
    }
    if (Test-Path "$State.outbox") {
        Copy-Item "$State.outbox" $OutboxBackup
        $hadOutbox = $true
    }
    if ($hadOld) {
        Move-Item $Exe $Backup
        if (Test-Path $SignaturePath) { Move-Item $SignaturePath $SignatureBackup }
        $swapped = $true
    }
    Move-Item $Candidate $Exe
    if (Test-Path $ArtifactSignatureText) { Copy-Item $ArtifactSignatureText $SignaturePath }
    $swapped = $true

    if ($ResetIdentity) {
        Remove-Item -Force -ErrorAction SilentlyContinue $State, "$State.outbox", $ServerFile
    }

    $securityArgs = @('-require-tls', '-update-verify', 'strict', '-update-public-key', $UpdatePublicKey)
    if ($LabMode) {
        $securityArgs = @('-lab-mode', '-update-verify', 'off')
        if ($UpdatePublicKey) { $securityArgs = @('-lab-mode', '-update-verify', 'strict', '-update-public-key', $UpdatePublicKey) }
    }
    if (-not (Test-Path $State)) {
        if ((Invoke-Agent -server "$Ws/ws/agent" -state $State -enroll-token $Token @securityArgs -enroll-only) -ne 0) {
            throw ("The server did not enrol this computer; its reason is on the line above.`n" +
                'An install token enrols a set number of computers and expires. If it is used up or expired, ' +
                'generate a new one in the console (Add device) and run the new command.')
        }
        Set-Content -Path $ServerFile -Value "$Ws/ws/agent"
        $enrolledNow = $true
    }

    Remove-Item -Force -ErrorAction SilentlyContinue $Health
    if (Test-Path $AgentLog) { $agentLogStart = (Get-Item $AgentLog).Length }
    $installArgs = @('-server', "$Ws/ws/agent", '-state', $State, '-health-file', $Health) + $securityArgs + $keptOptions
    if ($serviceExisted) {
        $newServicePath = ConvertTo-ServiceCommand -Executable $Exe -Arguments $installArgs
        & sc.exe config rmm-agent binPath= $newServicePath | Out-Null
        if ($LASTEXITCODE -ne 0) { throw 'Service configuration update failed' }
        Start-Service -Name 'rmm-agent'
    } else {
        # The command can create the service and then fail. Rollback must check
        # for and remove it even when its exit code is nonzero.
        $serviceInstalledByThisRun = $true
        if ((Invoke-Agent @installArgs -action install) -ne 0) { throw 'Service install failed' }
        if ((Invoke-Agent -action start) -ne 0) { throw 'Service start failed' }
    }

    Write-Host 'Waiting for an authenticated agent connection...'
    $candidateVersion = (& $Exe -print-version).Trim()
    $healthy = $false
    for ($attempt = 0; $attempt -lt 60; $attempt++) {
        if (Test-Path $Health) {
            try {
                $healthData = Get-Content -Raw $Health | ConvertFrom-Json
                if ($healthData.version -eq $candidateVersion -and $healthData.agent_id) { $healthy = $true; break }
            } catch { }
        }
        Start-Sleep -Seconds 1
    }
    if (-not $healthy) {
        Show-AgentLog
        $message = 'Agent did not report a healthy authenticated connection'
        if ($enrolledNow) {
            $message += ("`nThis computer was enrolled before the connection failed, and the enrolment is kept: " +
                'once the cause is fixed, run this same command again (the token is not used again).')
        } else {
            # The token was not used: an existing enrolment was kept, which the
            # console may no longer know (deleted there, or the console rebuilt).
            $message += ("`nThis computer kept its existing enrolment, so the token was not used. If the console " +
                'no longer knows this computer (it was deleted there, or the console was rebuilt), run this ' +
                'command again with -ResetIdentity to enrol it as a new device.')
        }
        throw $message
    }

    $committed = $true
    Remove-Item -Force -ErrorAction SilentlyContinue $Backup, $SignatureBackup, $StateBackup, $OutboxBackup, $ServerFileBackup
    Set-Content -Path $ServerFile -Value "$Ws/ws/agent"

    # Opt-in, never silent: the agent downloads its remote-desktop sidecar to
    # rmm-remote.exe.new and runs it once to validate it, which Defender treats
    # as a service dropping and executing an unsigned binary. It quarantines the
    # download on every retry, and remote sessions then show a black screen with
    # no explanation. Excluding one directory is an operator's security decision,
    # so the installer states the trade-off and only acts when asked.
    if ($DefenderExclusion) {
        if (Get-Command Add-MpPreference -ErrorAction SilentlyContinue) {
            try {
                if (@((Get-MpPreference).ExclusionPath) -contains $Dir) {
                    Write-Host "Defender: $Dir is already excluded."
                } else {
                    Add-MpPreference -ExclusionPath $Dir
                    Write-Host "Defender: excluded $Dir."
                }
            } catch {
                # Managed by Intune/Group Policy, or refused by Tamper Protection.
                Write-Warning "Defender exclusion refused: $($_.Exception.Message)"
                Write-Warning 'Add it through Intune or Group Policy instead, or remote sessions may fail.'
            }
        } else {
            Write-Host 'Defender: not present on this host; no exclusion needed.'
        }
    } else {
        Write-Host 'Defender: no exclusion added. If remote sessions show a black screen, see docs/08-remote-access.md'
        Write-Host '          or run scripts/windows-defender-exclusion.ps1 on the endpoint.'
    }

    # Programs and Features is registered by the AGENT, at service start, not
    # here: installers do not re-run, so an endpoint installed before that entry
    # existed would never get one and its version would freeze at whatever first
    # wrote it. The service has already started and reported healthy by now.

    Write-Host 'Agent installed, connected, and healthy.'
} catch {
    if ($transactionStarted -and -not $committed) { Restore-Install }
    throw
} finally {
    if ($TempDir -and (Test-Path $TempDir)) { Remove-Item -Recurse -Force $TempDir }
}
