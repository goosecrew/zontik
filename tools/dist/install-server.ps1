# Ставит сервер Zontik на этот компьютер: копирует файлы, спрашивает пароль панели,
# открывает порт в домашней сети и включает автозапуск. Повторный запуск обновляет
# программу, а данные и пароль оставляет.
#   powershell -ExecutionPolicy Bypass -File .\install-server.ps1
#   ... -ChangePassword   сменить пароль панели
#   ... -Uninstall        убрать сервер, данные останутся в папке
param([string]$Address, [int]$Port = 8080, [switch]$ChangePassword, [switch]$Uninstall)
$ErrorActionPreference = 'Stop'
$name = 'Zontik Server'
$root = Join-Path $env:ProgramFiles $name
$exe = Join-Path $root 'zontik-server.exe'
$data = Join-Path $root 'data'

function Stop-Server {
    if (Get-ScheduledTask -TaskName $name -ErrorAction SilentlyContinue) { Stop-ScheduledTask -TaskName $name }
    for ($i = 0; $i -lt 50 -and (Get-Process zontik-server -ErrorAction SilentlyContinue | Where-Object { $_.Path -eq $exe }); $i++) { Start-Sleep -Milliseconds 200 }
}
function Set-Password {
    Write-Host 'Придумайте пароль панели, не короче 6 символов. При вводе он не виден,'
    Write-Host 'поэтому сначала проверьте раскладку клавиатуры: РУС или ENG.'
    & $exe set-password -data $data
    if ($LASTEXITCODE) { throw 'Пароль не сохранён, запустите команду ещё раз.' }
}

try {
    $me = [Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()
    if (-not $me.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) { throw 'Откройте PowerShell от имени администратора и повторите.' }

    if ($Uninstall) {
        Stop-Server
        Unregister-ScheduledTask -TaskName $name -Confirm:$false -ErrorAction SilentlyContinue
        Remove-NetFirewallRule -DisplayName $name -ErrorAction SilentlyContinue
        Write-Host "Сервер убран из автозапуска. Данные остались в папке $root, при желании удалите её."
        exit
    }
    if ($ChangePassword) {
        if (-not (Test-Path $exe)) { throw 'Сервер ещё не установлен.' }
        Set-Password
        exit
    }

    if (-not $Address) {
        $net = Get-NetIPConfiguration | Where-Object { $_.IPv4DefaultGateway -and $_.NetAdapter.Status -eq 'Up' } | Select-Object -First 1
        if (-not $net) { throw 'Не нашёл подключения к сети. Укажите адрес сами: -Address 192.168.1.50' }
        $Address = @($net.IPv4Address)[0].IPAddress
    }
    $url = "http://${Address}:$Port"

    Write-Host "Копирую файлы в $root..."
    Stop-Server
    New-Item -ItemType Directory -Force $root, $data | Out-Null
    # Базу читают только система, администраторы и сам сервер (Local Service).
    icacls $data /inheritance:r /grant '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' '*S-1-5-19:(OI)(CI)M' | Out-Null
    if ($LASTEXITCODE) { throw 'Не удалось закрыть папку с данными.' }
    Copy-Item -Force (Join-Path $PSScriptRoot 'zontik-server.exe') $exe
    foreach ($r in Get-ChildItem -Directory (Join-Path $PSScriptRoot 'releases')) {
        $to = Join-Path $root "releases\$($r.Name)"
        if (-not (Test-Path $to)) { New-Item -ItemType Directory -Force (Split-Path $to) | Out-Null; Copy-Item -Recurse $r.FullName $to }
    }
    if (-not (Test-Path (Join-Path $data 'zontik.db'))) {
        # Без пароля базу не оставляем: иначе повторный запуск о нём бы не спросил.
        try { Set-Password } catch { Remove-Item (Join-Path $data 'zontik.db*'); throw }
    }

    Write-Host 'Открываю порт в домашней сети...'
    Remove-NetFirewallRule -DisplayName $name -ErrorAction SilentlyContinue
    New-NetFirewallRule -DisplayName $name -Direction Inbound -Action Allow -Protocol TCP -LocalPort $Port -Program $exe -Profile Private, Domain | Out-Null

    Write-Host 'Включаю автозапуск...'
    $run = "-data `"$data`" -releases `"$root\releases`" -addr :$Port -url $url -log `"$data\server.log`""
    Register-ScheduledTask -Force -TaskName $name -Description 'Веб-панель родительского контроля Zontik.' `
        -Action (New-ScheduledTaskAction -Execute $exe -Argument $run -WorkingDirectory $root) `
        -Trigger (New-ScheduledTaskTrigger -AtStartup) `
        -Principal (New-ScheduledTaskPrincipal -UserId 'NT AUTHORITY\LOCAL SERVICE' -LogonType ServiceAccount) `
        -Settings (New-ScheduledTaskSettingsSet -ExecutionTimeLimit 0 -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries) | Out-Null
    Start-ScheduledTask -TaskName $name
    $ok = $false
    for ($i = 0; $i -lt 50 -and -not $ok; $i++) {
        try { Invoke-WebRequest -UseBasicParsing -TimeoutSec 2 "$url/login" | Out-Null; $ok = $true } catch { Start-Sleep -Milliseconds 300 }
    }
    if (-not $ok) { throw "Сервер не отвечает по адресу $url. Посмотрите $data\server.log" }

    if (Get-NetConnectionProfile | Where-Object { $_.NetworkCategory -eq 'Public' }) {
        Write-Host 'Внимание: сеть помечена как общедоступная, другие устройства не откроют панель.' -ForegroundColor Yellow
        Write-Host 'Параметры > Сеть и Интернет > Свойства > Частные.' -ForegroundColor Yellow
    }
    Write-Host "Готово. Панель: $url" -ForegroundColor Green
} catch {
    Write-Host "Ошибка: $($_.Exception.Message)" -ForegroundColor Red
    exit 1
}
