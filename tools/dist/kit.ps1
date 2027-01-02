# Собирает комплект для установки: dist\zontik-<версия> и такой же zip.
#   powershell -ExecutionPolicy Bypass -File tools\dist\kit.ps1 -Version 0.1.0
param([Parameter(Mandatory)][string]$Version, [string]$To = 'dist', [string]$Releases = 'releases')
$ErrorActionPreference = 'Stop'
$kit = Join-Path $To "zontik-$Version"
foreach ($p in $kit, "$kit.zip") { if (Test-Path $p) { throw "$p уже есть" } }
function Invoke-Go { & go @args; if ($LASTEXITCODE) { throw "go $args" } }
$launcher = Join-Path $To "launcher-$Version"
if (-not (Test-Path (Join-Path $Releases $Version))) { Invoke-Go run ./cmd/zontik-release build -version $Version -out $Releases -dist $launcher }
elseif (-not (Test-Path "$launcher\zontik-launcher.exe")) { throw "Релиз $Version есть, а установщика к нему нет в $launcher" }
New-Item -ItemType Directory "$kit\server\releases", "$kit\child" | Out-Null
$env:CGO_ENABLED = '0'
Invoke-Go build -trimpath -ldflags "-s -w -X github.com/goosecrew/zontik/internal/version.Version=$Version" -o "$kit\server\zontik-server.exe" ./cmd/zontik-server
Copy-Item "$PSScriptRoot\install-server.ps1" "$kit\server"
Copy-Item -Recurse (Join-Path $Releases $Version) "$kit\server\releases"
Copy-Item "$launcher\zontik-launcher.exe" "$kit\child"
if (Test-Path docs\guide.pdf) { Copy-Item docs\guide.pdf "$kit\Руководство.pdf" } else { Write-Warning 'Нет docs\guide.pdf, комплект без руководства' }
Compress-Archive $kit "$kit.zip"
Write-Host "Комплект: $kit и $kit.zip"
