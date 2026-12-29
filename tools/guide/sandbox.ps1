# Готовит Windows Sandbox, где walk.ps1 проходит руководство на файлах из dist:
#   powershell -ExecutionPolicy Bypass -File tools\guide\sandbox.ps1 -Kit dist\zontik-0.1.0 -Next <папка со следующей версией>
param([Parameter(Mandatory)][string]$Kit, [Parameter(Mandatory)][string]$Next, [string]$To = (Join-Path $env:USERPROFILE 'zontik-sandbox\guide'))
$ErrorActionPreference = 'Stop'
if (Test-Path $To) { throw "Папка $To уже есть, укажите другую через -To" }
New-Item -ItemType Directory "$To\scripts", "$To\results" | Out-Null
Copy-Item "$PSScriptRoot\walk.ps1", "$PSScriptRoot\..\sandbox\probe.ps1" "$To\scripts"
Copy-Item -Recurse $Kit "$To\kit"
Copy-Item -Recurse $Next "$To\next"
$folders = foreach ($f in @('scripts', 'true'), @('kit', 'true'), @('next', 'true'), @('results', 'false')) {
    "    <MappedFolder><HostFolder>$To\$($f[0])</HostFolder><SandboxFolder>C:\$($f[0])</SandboxFolder><ReadOnly>$($f[1])</ReadOnly></MappedFolder>"
}
$wsb = @"
<Configuration>
  <Networking>Enable</Networking>
  <MemoryInMB>4096</MemoryInMB>
  <MappedFolders>
$($folders -join "`r`n")
  </MappedFolders>
  <LogonCommand><Command>powershell -NoExit -NoProfile -ExecutionPolicy Bypass -File C:\scripts\walk.ps1</Command></LogonCommand>
</Configuration>
"@
[IO.File]::WriteAllText("$To\zontik.wsb", $wsb)
Write-Host "Готово: $To\zontik.wsb"
