# Ставит сервер Zontik на этот компьютер: спрашивает порт и пароль панели, копирует
# файлы, открывает порт в домашней сети и включает автозапуск. Повторный запуск
# обновляет программу, а данные, пароль и порт оставляет.
#   powershell -ExecutionPolicy Bypass -File .\install-server.ps1
#   ... -ChangePassword   сменить пароль панели
#   ... -Port 8090        сменить порт панели
#   ... -Uninstall        убрать сервер, данные останутся в папке
#   ... -Uninstall -RemoveData   убрать сервер вместе с паролем, правилами и журналом
param([string]$Address, [int]$Port, [switch]$ChangePassword, [switch]$Uninstall, [switch]$RemoveData)
$ErrorActionPreference = 'Stop'
$name = 'Zontik Server'
$root = Join-Path $env:ProgramFiles $name
$exe = Join-Path $root 'zontik-server.exe'
$data = Join-Path $root 'data'
$db = Join-Path $data 'zontik.db'

function Stop-Server {
    if (Get-ScheduledTask -TaskName $name -ErrorAction SilentlyContinue) { Stop-ScheduledTask -TaskName $name }
    for ($i = 0; $i -lt 50 -and (Get-Process zontik-server -ErrorAction SilentlyContinue | Where-Object { $_.Path -eq $exe }); $i++) { Start-Sleep -Milliseconds 200 }
    Get-Process zontik-server -ErrorAction SilentlyContinue | Where-Object { $_.Path -eq $exe } | Stop-Process -Force
}
# Порт и адрес прошлой установки, если она была.
function Get-Installed {
    $task = Get-ScheduledTask -TaskName $name -ErrorAction SilentlyContinue
    if ($task -and $task.Actions[0].Arguments -match '-addr :(\d+) -url (\S+)') { @{ Port = [int]$Matches[1]; Url = $Matches[2] } }
}
# Почему порт не подходит; пусто, если подходит.
function Get-PortProblem([int]$p) {
    if ($p -lt 1024 -or $p -gt 65535) { return 'Нужно число от 1024 до 65535.' }
    if (@(1719, 1720, 1723, 2049, 3659, 4045, 4190, 5060, 5061, 6000, 6566, 6679, 6697, 10080) + 6665..6669 -contains $p) { return "Порт $p не открывают браузеры, выберите другой." }
    $busy = @(Get-NetTCPConnection -State Listen -LocalPort $p -ErrorAction SilentlyContinue | ForEach-Object { Get-Process -Id $_.OwningProcess -ErrorAction SilentlyContinue })
    if ($busy.Count) {
        $other = $busy | Where-Object { $_.Path -ne $exe } | Select-Object -First 1
        if ($other) { return "Порт $p уже занят программой $($other.ProcessName), выберите другой." }
        return
    }
    # Часть портов Windows держит для себя. Только bind, без listen: иначе спросит брандмауэр.
    $s = New-Object Net.Sockets.Socket 'InterNetwork', 'Stream', 'Tcp'
    try { $s.ExclusiveAddressUse = $true; $s.Bind((New-Object Net.IPEndPoint ([Net.IPAddress]::Any, $p))) }
    catch { return "Порт $p занять нельзя, выберите другой." }
    finally { $s.Close() }
}
function Read-Port([int]$suggest) {
    while (Get-PortProblem $suggest) { $suggest++ }
    Write-Host 'На каком порту открывать панель? Число от 1024 до 65535, оно войдёт в адрес панели.'
    while ($true) {
        $answer = "$(Read-Host "Порт (просто Enter: $suggest)")".Trim()
        if (-not $answer) { return $suggest }
        $p = 0
        $problem = if ([int]::TryParse($answer, [ref]$p)) { Get-PortProblem $p } else { 'Нужно число от 1024 до 65535.' }
        if (-not $problem) { return $p }
        Write-Host $problem -ForegroundColor Yellow
    }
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

    if ($RemoveData -and -not $Uninstall) { throw '-RemoveData работает только вместе с -Uninstall.' }
    if ($Uninstall) {
        Stop-Server
        Unregister-ScheduledTask -TaskName $name -Confirm:$false -ErrorAction SilentlyContinue
        Remove-NetFirewallRule -DisplayName $name -ErrorAction SilentlyContinue
        if ($RemoveData) {
            # Антивирус отпускает файлы не сразу
            for ($i = 0; (Test-Path $root) -and $i -lt 20; $i++) { try { Remove-Item -Recurse -Force $root } catch { Start-Sleep -Milliseconds 500 } }
            if (Test-Path $root) { throw "Сервер остановлен, но папку $root удалить не вышло. Закройте открытые в ней окна и повторите." }
            Write-Host 'Сервер удалён вместе с паролем, правилами и журналом.'
        } else {
            Write-Host "Сервер убран. Пароль, правила и журнал остались в папке $data."
            Write-Host 'Чтобы удалить и их, повторите команду с -Uninstall -RemoveData.'
        }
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
    $old = Get-Installed
    $fresh = -not (Test-Path $db)
    if ($Port) { $problem = Get-PortProblem $Port; if ($problem) { throw $problem } }
    elseif ($old -and -not $fresh) { $Port = $old.Port; Write-Host "Порт прежний: $Port." }
    else { $Port = Read-Port $(if ($old) { $old.Port } else { 8080 }) }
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
    if ($fresh) {
        # Без пароля базу не оставляем: иначе повторный запуск о нём бы не спросил.
        try { Set-Password } catch { Remove-Item "$db*"; throw }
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
    if ($old -and -not $fresh -and $old.Url -ne $url) {
        Write-Host "Адрес панели сменился, раньше был $($old.Url). Уже подключённые компьютеры" -ForegroundColor Yellow
        Write-Host 'ребёнка его не узнают. Получите для каждого в панели новый код подключения и' -ForegroundColor Yellow
        Write-Host 'выполните на нём команду из панели: удалять Zontik для этого не нужно.' -ForegroundColor Yellow
    }
    Write-Host "Готово. Панель: $url" -ForegroundColor Green
} catch {
    Write-Host "Ошибка: $($_.Exception.Message)" -ForegroundColor Red
    exit 1
}
