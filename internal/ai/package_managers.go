package ai

// Jobs run as SYSTEM on Windows and as root on a Mac, so a bare `winget` or
// `brew` fails: winget's per-user alias is not on SYSTEM's PATH, and Homebrew
// refuses to run as root. These scripts find winget.exe, and run brew as the
// account that owns it. args is passed through as is: callers must have
// validated every value in it.

const wingetPS = `$ErrorActionPreference = 'Continue'
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
function Find-Winget {
  $c = Get-Command winget.exe -ErrorAction SilentlyContinue
  if ($c) { return $c.Source }
  $d = Get-ChildItem -Path "$env:ProgramFiles\WindowsApps" -Filter 'Microsoft.DesktopAppInstaller_*__8wekyb3d8bbwe' -Directory -ErrorAction SilentlyContinue |
    Sort-Object { try { [version](($_.Name -split '_')[1]) } catch { [version]'0.0' } } -Descending |
    Where-Object { Test-Path (Join-Path $_.FullName 'winget.exe') } | Select-Object -First 1
  if ($d) { return (Join-Path $d.FullName 'winget.exe') }
  return $null
}
$w = Find-Winget
`

const brewSH = `brew=""
for b in /opt/homebrew/bin/brew /usr/local/bin/brew; do
  if [ -x "$b" ]; then brew="$b"; break; fi
done
owner=""
if [ -n "$brew" ]; then owner=$(stat -f%Su "$brew" 2>/dev/null); fi
runbrew() {
  sudo -u "$owner" -H env HOMEBREW_NO_ANALYTICS=1 HOMEBREW_NO_ENV_HINTS=1 HOMEBREW_NO_AUTO_UPDATE=1 "$brew" "$@"
}
`

// wingetRun returns a PowerShell script that finds winget.exe and runs it with
// args, exiting with winget's exit code.
func wingetRun(args string) string {
	return wingetPS + `if (-not $w) { Write-Output 'winget was not found on this computer (App Installer is missing or not set up).'; exit 1 }
& $w ` + args + `
exit $LASTEXITCODE
`
}

// brewRun returns a shell script that runs Homebrew with args as the account
// that owns the Homebrew installation, exiting with brew's exit code. The
// command is spelled `brew <args>` (a function wrapping runbrew) so the AI
// release deny list still reads it as an install or uninstall.
func brewRun(args string) string {
	return brewSH + `if [ -z "$brew" ] || [ -z "$owner" ]; then echo 'Homebrew is not installed on this Mac.'; exit 1; fi
brew() { runbrew "$@"; }
brew ` + args + `
`
}
