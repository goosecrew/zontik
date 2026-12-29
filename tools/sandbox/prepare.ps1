# Собирает всё для проверки в Windows Sandbox. Запускать из корня репозитория:
#   powershell -ExecutionPolicy Bypass -File tools\sandbox\prepare.ps1
param([string]$To = (Join-Path $env:USERPROFILE 'zontik-sandbox'))
$ErrorActionPreference = 'Stop'
$bin = Join-Path $To 'bin'; $results = Join-Path $To 'results'
foreach ($d in $bin, $results) { if (Test-Path $d) { Remove-Item -Recurse -Force $d }; New-Item -ItemType Directory $d | Out-Null }
function Invoke-Go { & go @args; if ($LASTEXITCODE) { throw "go $args" } }
$key = Join-Path $bin 'test.key' # одноразовый ключ, настоящий здесь не нужен
Invoke-Go run ./cmd/zontik-release keygen -key $key | Out-Null
Invoke-Go build -o "$bin\server.exe" ./cmd/zontik-server
Invoke-Go run ./cmd/zontik-release build -key $key -version 0.2.0 -out "$bin\releases" -dist "$bin\dist"
Invoke-Go run ./cmd/zontik-release build -key $key -version 0.1.0 -out "$bin\releases" -dist "$bin\dist"
Move-Item "$bin\dist\zontik-launcher.exe" $bin
Remove-Item "$bin\dist", $key -Recurse
Copy-Item "$PSScriptRoot\check.ps1", "$PSScriptRoot\probe.ps1", "$PSScriptRoot\restricted.ps1", "internal\desktop\bin\zontik-ui.exe" $bin
& "$env:WINDIR\Microsoft.NET\Framework64\v4.0.30319\csc.exe" -nologo -codepage:65001 -utf8output -target:exe "-out:$bin\cycles.exe" "$PSScriptRoot\Cycles.cs"
if ($LASTEXITCODE) { throw 'Cycles.cs не собрался' }
$wsb = @"
<Configuration>
  <Networking>Disable</Networking>
  <MemoryInMB>4096</MemoryInMB>
  <MappedFolders>
    <MappedFolder><HostFolder>$bin</HostFolder><SandboxFolder>C:\zontik</SandboxFolder><ReadOnly>true</ReadOnly></MappedFolder>
    <MappedFolder><HostFolder>$results</HostFolder><SandboxFolder>C:\results</SandboxFolder><ReadOnly>false</ReadOnly></MappedFolder>
  </MappedFolders>
  <LogonCommand><Command>powershell -NoExit -NoProfile -ExecutionPolicy Bypass -Command "&amp; C:\zontik\cycles.exe C:\zontik\zontik-ui.exe 40 C:\results\cycles.txt; &amp; C:\zontik\check.ps1 -Restarts 6"</Command></LogonCommand>
</Configuration>
"@
[IO.File]::WriteAllText((Join-Path $To 'zontik.wsb'), $wsb) # UTF-8 без BOM
Write-Host "Готово: $To\zontik.wsb, результаты появятся в $results"
