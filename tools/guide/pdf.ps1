# Собирает docs\guide.pdf из guide.html через Edge:
#   powershell -ExecutionPolicy Bypass -File tools\guide\pdf.ps1
$ErrorActionPreference = 'Stop'
$html = (New-Object Uri "$PSScriptRoot\guide.html").AbsoluteUri
$pdf = Join-Path (Resolve-Path "$PSScriptRoot\..\..\docs") 'guide.pdf'
$profileDir = Join-Path $env:TEMP "zontik-pdf-$PID"
$edge = "${env:ProgramFiles(x86)}\Microsoft\Edge\Application\msedge.exe"
$started = Get-Date
$p = Start-Process $edge -PassThru -Wait -ArgumentList '--headless=new', '--disable-gpu', "--user-data-dir=`"$profileDir`"", '--no-pdf-header-footer', '--generate-pdf-document-outline', "--print-to-pdf=`"$pdf`"", "`"$html`""
Remove-Item -Recurse -Force $profileDir -ErrorAction SilentlyContinue
if (-not (Test-Path $pdf) -or (Get-Item $pdf).LastWriteTime -lt $started) { throw 'Edge не собрал PDF' }
Write-Host "Готово: $pdf"
