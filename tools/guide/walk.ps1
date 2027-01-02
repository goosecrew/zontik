# Проходит руководство шаг за шагом на настоящих файлах из dist и снимает экран.
# Запускается внутри Windows Sandbox, готовит её tools\guide\sandbox.ps1.
param([string]$Kit = 'C:\kit', [string]$Next = 'C:\next', [string]$Out = 'C:\results')
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
if ($env:USERNAME -ne 'WDAGUtilityAccount') { throw 'Запускайте только внутри Windows Sandbox.' }
$log = Join-Path $Out 'log.txt'
[IO.File]::WriteAllText($log, '')
$script:good = 0; $script:bad = 0
function Write-Log($t) { $l = (Get-Date -Format 'HH:mm:ss') + ' ' + $t; Write-Host $l; [IO.File]::AppendAllText($log, $l + "`r`n") }
function Test-Step($what, $ok, $more = '') { if ($ok) { $script:good++; Write-Log "OK    $what $more" } else { $script:bad++; Write-Log "ПЛОХО $what $more" } }
function Wait-Until($what, [scriptblock]$test, $limit = 60) {
    $c = [Diagnostics.Stopwatch]::StartNew()
    while ($c.Elapsed.TotalSeconds -lt $limit) {
        try { $r = & $test } catch { $r = $null }
        if ($r) { Test-Step $what $true ('за {0:N1} с' -f $c.Elapsed.TotalSeconds); return $r }
        Start-Sleep -Milliseconds 150
    }
    Test-Step $what $false "не дождался за $limit с"
}
. "$PSScriptRoot\probe.ps1"
$base = 'http://192.168.1.50:8080'
$version = (Get-ChildItem "$Next\server\releases" | Select-Object -Last 1).Name
function Read-Answer($r) { [Text.Encoding]::UTF8.GetString($r.RawContentStream.ToArray()) }
function Get-Page($path) { Read-Answer (Invoke-WebRequest -UseBasicParsing -WebSession $web -TimeoutSec 10 ($base + $path)) }
function Send-Form($path, $form) { Read-Answer (Invoke-WebRequest -UseBasicParsing -WebSession $web -TimeoutSec 10 -Method Post -Body $form ($base + $path)) }
function Send-Keys($text) { foreach ($c in $text.ToUpper().ToCharArray()) { [Probe]::Chord([byte[]]@([byte]$c)) | Out-Null } }
function Send-Enter { [Probe]::Chord([byte[]]@(0x0D)) | Out-Null }
function Save-Window($h, $name, $pad = 0) { $e = [Probe]::Crop($h, $pad, "$Out\$name.png"); if ($e) { Test-Step "снимок $name" $false $e } }
function Open-Console($dir) {
    # Так же, как «Файл > Запустить Windows PowerShell от имени администратора» в папке
    $p = Start-Process powershell -PassThru -WorkingDirectory $dir -ArgumentList '-NoLogo -NoProfile -NoExit -Command "[Console]::SetWindowSize(120, 16); Clear-Host"'
    for ($i = 0; $i -lt 100; $i++) { $h = [Probe]::Find('powershell', $p.Id); if ($h) { break }; Start-Sleep -Milliseconds 100 }
    Start-Sleep 2
    [Probe]::Open($h) | Out-Null
    @{ Id = $p.Id; Window = $h }
}
function Send-Command($console, $text) {
    Set-Clipboard $text
    for ($i = 0; $i -lt 10; $i++) { [Probe]::Open($console.Window) | Out-Null; Start-Sleep -Milliseconds 500; if ([Probe]::IsFront($console.Window)) { break } }
    if ($i -eq 10) { throw 'Консоль не вышла вперёд, вводить некуда.' }
    [Probe]::Chord([byte[]]@(0x11, 0x56)) | Out-Null
    Start-Sleep -Milliseconds 700
    Send-Enter
}
Add-Type -AssemblyName UIAutomationClient, UIAutomationTypes
$ae = [System.Windows.Automation.AutomationElement]
function Click-Element($e, [bool]$right = $false) { $r = $e.Current.BoundingRectangle; [Probe]::Click([int]($r.X + $r.Width / 2), [int]($r.Y + $r.Height / 2), $right) | Out-Null }
# Ставит сервер: порт (пусто = просто Enter) и пароль вводятся с клавиатуры
function Install-Server($console, [string[]]$ports, $password, $url) {
    Send-Command $console 'powershell -ExecutionPolicy Bypass -File .\install-server.ps1'
    Start-Sleep 5
    foreach ($p in $ports) { if ($p) { Send-Keys $p }; Send-Enter; Start-Sleep 2 }
    Wait-Until 'сервер скопирован' { Test-Path 'C:\Program Files\Zontik Server\data\zontik.db' } 40 | Out-Null
    Start-Sleep 2
    if ($url -eq $base) { Save-Window $console.Window 'server-password' }
    Send-Keys $password; Send-Enter; Start-Sleep 1; Send-Keys $password; Send-Enter
    Wait-Until "панель открывается: $url" { Invoke-WebRequest -UseBasicParsing "$url/login" -SessionVariable script:web } 60 | Out-Null
}
# Подключает компьютер командой со страницы панели, как есть. Готово, когда служба
# работает, а компьютер с этим названием в панели на связи.
function Install-Child($console, $what, $name = 'Компьютер Пети') {
    $page = Send-Form '/devices' @{ name = $name }
    $command = [Net.WebUtility]::HtmlDecode([regex]::Match($page, '(?s)<pre>(.*?)</pre>').Groups[1].Value).Trim()
    Write-Log "команда из панели: $command"
    Send-Command $console $command
    Wait-Until $what { (Get-Service Zontik).Status -eq 'Running' -and (Get-Page '/') -match ('<strong>' + [regex]::Escape($name) + '</strong><small>[^<]*на связи') } 90 | Out-Null
}
# Значок Zontik в трее: координаты его середины. Сначала раскрывает стрелку «^».
function Find-Tray {
    $tray = $ae::RootElement.FindAll('Children', [System.Windows.Automation.Condition]::TrueCondition) | Where-Object { $_.Current.ClassName -eq 'Shell_TrayWnd' }
    $arrow = $tray.FindAll('Descendants', [System.Windows.Automation.Condition]::TrueCondition) | Where-Object { $_.Current.ClassName -eq 'Button' -and -not $_.Current.Name } | Select-Object -Last 1
    if ($arrow -and -not [Probe]::Yellow(520, 300)) { Click-Element $arrow; Start-Sleep 1 }
    [Probe]::Yellow(520, 300)
}
function Get-UI { Get-CimInstance Win32_Process -Filter "Name like 'zontik-ui%'" | Select-Object -First 1 }

try {
    Set-WinUserLanguageList en-US, ru-RU -Force
    # Домашняя сеть, как в руководстве: адрес 192.168.1.50 и частный профиль
    $if = (Get-NetAdapter | Where-Object Status -eq 'Up' | Select-Object -First 1).ifIndex
    Set-NetIPInterface -InterfaceIndex $if -Dhcp Disabled
    Get-NetIPAddress -InterfaceIndex $if -AddressFamily IPv4 -ErrorAction SilentlyContinue | Remove-NetIPAddress -Confirm:$false
    Get-NetRoute -InterfaceIndex $if -DestinationPrefix '0.0.0.0/0' -ErrorAction SilentlyContinue | Remove-NetRoute -Confirm:$false
    New-NetIPAddress -InterfaceIndex $if -IPAddress 192.168.1.50 -PrefixLength 24 -DefaultGateway 192.168.1.1 | Out-Null
    Wait-Until 'сеть стала частной' { Get-NetConnectionProfile | Set-NetConnectionProfile -NetworkCategory Private; (Get-NetConnectionProfile).NetworkCategory -eq 'Private' } 40 | Out-Null
    Copy-Item -Recurse $Kit C:\Zontik

    # Шаг 1. Сервер
    $c = Open-Console 'C:\Zontik\server'
    # До 0.1.2 установщик о порте не спрашивал
    $ask = @(if (Select-String -Quiet 'Read-Port' C:\Zontik\server\install-server.ps1) { '' })
    Install-Server $c $ask '20262026' $base
    Start-Sleep 3
    Save-Window $c.Window 'server-done'
    $owner = Get-CimInstance Win32_Process -Filter "Name='zontik-server.exe'" | ForEach-Object { (Invoke-CimMethod -InputObject $_ -MethodName GetOwner).User }
    Test-Step 'сервер работает не от администратора' ($owner -eq 'LOCAL SERVICE') $owner
    Test-Step 'обычные пользователи не читают базу' (-not ((Get-Acl 'C:\Program Files\Zontik Server\data').Access | Where-Object { $_.IdentityReference -match 'Users|Пользователи' }))
    Test-Step 'правило брандмауэра' ((Get-NetFirewallRule -DisplayName 'Zontik Server').Enabled -eq 'True')
    Test-Step 'пароль подходит' ((Send-Form '/login' @{ password = '20262026' }) -match 'Добавить компьютер')
    Send-Form '/code' @{ code = '246810' } | Out-Null

    # Шаг 2. Компьютер ребёнка: команда берётся со страницы панели как есть
    $c2 = Open-Console 'C:\Zontik\child'
    Install-Child $c2 'служба установлена командой из панели'
    Start-Sleep 2
    Save-Window $c2.Window 'child-done'
    if (Test-Path "$Kit\server\releases\$version") {
        # Первый раз после установки Zontik рассказывает, где его значок
        Wait-Until 'подсказка про значок' { $u = Get-UI; $u -and [Probe]::FindForm($u.ProcessId) } 30 | Out-Null
        Start-Sleep 1
        [Probe]::Corner(520, 220, "$Out\hello.png") | Out-Null
    }
    $device = [regex]::Match((Get-Page '/'), '/devices/([\w-]+)"').Groups[1].Value
    $sid = Wait-Until 'компьютер на связи' { $m = [regex]::Match((Get-Page "/devices/$device"), 'id="u-(S-1-[\d-]+)"'); if ($m.Success) { $m.Groups[1].Value } }
    function Set-Rules($form) { $form.managed = '1'; $form.reset = '4'; Send-Form "/devices/$device/users/$sid/settings" $form | Out-Null }
    Stop-Process -Id $c.Id, $c2.Id -Force
    # Окно самой проверки не должно попасть в снимки
    (New-Object -ComObject Shell.Application).MinimizeAll()

    # Шаг 3. Значок у родителя: контроль ещё ни для кого не включён. До 0.2.0 его не было
    [Probe]::Chord([byte[]]@(0x10)) | Out-Null
    $fresh = Test-Path "$Kit\server\releases\$version"
    if ($fresh) {
        Wait-Until 'окна запущены и без контроля' { Get-UI } 30 | Out-Null
        Wait-Until 'подсказка про значок ушла сама' { -not [Probe]::FindForm((Get-UI).ProcessId) } 40 | Out-Null
        $icon = Wait-Until 'значок у родителя' { Find-Tray } 15
        if ($icon) {
            [Probe]::Click($icon[0], $icon[1], $false) | Out-Null
            $form = Wait-Until 'окно значка у родителя' { [Probe]::FindForm((Get-UI).ProcessId) } 10
            Start-Sleep 1
            if ($form) { Save-Window $form 'tray-parent' }
            [Probe]::Chord([byte[]]@(0x1B)) | Out-Null
            Start-Sleep 1
        } else { [Probe]::Corner(520, 300, "$Out\tray-parent-missing.png") | Out-Null }
    }

    # Шаг 4. Что видит ребёнок
    Set-Rules @{ minutes = '11' }
    Wait-Until 'окна запущены' { Get-UI } | Out-Null
    Wait-Until 'правила дошли до компьютера' { (Get-Page "/devices/$device") -match 'осталось (10|11) мин' } 40 | Out-Null
    Start-Sleep 3
    if ($fresh) {
        # Сразу Windows значок из-за стрелки не выпускает, только со следующего входа
        Test-Step 'со следующего входа значок ребёнка будет на виду' ((Get-ItemProperty 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Explorer').EnableAutoTray -eq 0)
    }
    $icon = Wait-Until 'значок в трее' { Find-Tray } 15
    if (-not $icon) { [Probe]::Corner(520, 300, "$Out\tray-missing.png") | Out-Null }
    if ($icon -and $fresh) {
        # Щелчок левой кнопкой: окно с остатком
        [Probe]::Click($icon[0], $icon[1], $false) | Out-Null
        $form = Wait-Until 'окно значка у ребёнка' { [Probe]::FindForm((Get-UI).ProcessId) } 10
        Start-Sleep 1
        [Probe]::Corner(520, 360, "$Out\tray-info.png") | Out-Null
        [Probe]::Chord([byte[]]@(0x1B)) | Out-Null
        Start-Sleep 1
        Test-Step 'окно значка закрылось по Esc' (-not [Probe]::FindForm((Get-UI).ProcessId))
        $icon = Find-Tray # после щелчка Windows могла свернуть скрытые значки
    }
    if ($icon) {
        [Probe]::Click($icon[0], $icon[1], $true) | Out-Null
        Start-Sleep 1
        [Probe]::Corner(520, 300, "$Out\tray.png") | Out-Null
        # Меню раскрывается влево и вверх от значка, «Продлить время…» в нём нижняя строка
        [Probe]::Click($icon[0] - 100, $icon[1] - 18, $false) | Out-Null
        $form = Wait-Until 'окно продления' { [Probe]::FindForm((Get-UI).ProcessId) } 10
        Start-Sleep 1
        if ($form) { Save-Window $form 'extend' }
        [Probe]::Chord([byte[]]@(0x12, 0x73)) | Out-Null
        Start-Sleep 1
        Test-Step 'окно продления закрылось' (-not [Probe]::FindForm((Get-UI).ProcessId))
    }
    Wait-Until 'предупреждение за 10 минут' {
        [Probe]::Chord([byte[]]@(0x10)) | Out-Null
        [Probe]::FindForm((Get-UI).ProcessId)
    } 100 | Out-Null
    Start-Sleep 1
    [Probe]::Corner(520, 220, "$Out\warning.png") | Out-Null

    Send-Form "/devices/$device/message" @{ text = 'Пора ужинать' } | Out-Null
    $box = Wait-Until 'сообщение на экране' {
        $ae::RootElement.FindAll('Children', [System.Windows.Automation.Condition]::TrueCondition) | Where-Object { $_.Current.ClassName -eq '#32770' -and $_.Current.Name -eq 'Zontik' }
    } 30
    Start-Sleep 1
    [Probe]::Shot("$Out\message.png") | Out-Null
    if ($box) {
        $r = $box.Current.BoundingRectangle
        [Probe]::Click([int]($r.Right - 66), [int]($r.Bottom - 26), $false) | Out-Null
        Start-Sleep 1
        Test-Step 'сообщение закрывается кнопкой' (-not ($ae::RootElement.FindAll('Children', [System.Windows.Automation.Condition]::TrueCondition) | Where-Object { $_.Current.ClassName -eq '#32770' }))
    }

    Start-Process explorer.exe "$env:WINDIR\System32\notepad.exe"
    $pad = Wait-Until 'Блокнот запущен' { [Probe]::Find('notepad', 0) } 20
    [Probe]::Open($pad) | Out-Null
    Wait-Until 'панель заметила программу' { (Get-Page "/devices/$device") -match '<option value="[^"]*\\notepad\.exe"' } 40 | Out-Null
    Send-Form "/devices/$device/users/$sid/apps" @{ path = "$env:WINDIR\System32\notepad.exe"; banned = '1' } | Out-Null
    Wait-Until 'программа свёрнута' { [Probe]::Hidden($pad) } 30 | Out-Null
    Start-Sleep 2
    $form = [Probe]::FindForm((Get-UI).ProcessId)
    if ($form) { Save-Window $form 'app-closed' } else { Test-Step 'окно про программу' $false }
    Get-Process notepad | Stop-Process -Force

    Set-Rules @{ minutes = '1' }
    Wait-Until 'лимит закрыл экран' { [Probe]::Chord([byte[]]@(0x10)) | Out-Null; [Probe]::Input().StartsWith('zontik-lock-') } 90 | Out-Null
    Start-Sleep 2
    [Probe]::Shot("$Out\lock.png") | Out-Null
    Send-Keys '1111'; Send-Enter; Start-Sleep 2
    [Probe]::Shot("$Out\lock-wrong.png") | Out-Null
    Send-Keys '246810'; Send-Enter
    Wait-Until 'родительский код открыл экран' { [Probe]::Input() -eq 'Default' } 15 | Out-Null

    # Обновление: новая папка server поверх старой, пароль не спрашивается
    $c = Open-Console 'C:\'
    Copy-Item -Recurse $Next C:\Zontik-new
    $was = (Get-Process zontik-server).StartTime
    Send-Command $c 'cd C:\Zontik-new\server; powershell -ExecutionPolicy Bypass -File .\install-server.ps1'
    Wait-Until 'сервер обновлён и снова работает' { $p = Get-Process zontik-server -ErrorAction SilentlyContinue; $p -and $p.StartTime -gt $was -and (Invoke-WebRequest -UseBasicParsing "$base/login") } 60 | Out-Null
    # Именно строка «Версия агента»: номер версии есть на странице и в подсказках
    Wait-Until 'агент обновился сам' { (Get-Page "/devices/$device") -match ('Версия агента</dt><dd>' + [regex]::Escape($version) + '<') } 150 | Out-Null
    Start-Sleep 3
    Save-Window $c.Window 'server-update'
    if (-not $fresh) {
        # Обновились со старой версии: окна уже новые, со значком и окном по щелчку
        (New-Object -ComObject Shell.Application).MinimizeAll()
        Wait-Until 'после обновления окна запущены' { Get-UI } 40 | Out-Null
        Wait-Until 'подсказка про значок после обновления' { [Probe]::FindForm((Get-UI).ProcessId) } 40 | Out-Null
        Wait-Until 'подсказка ушла сама' { -not [Probe]::FindForm((Get-UI).ProcessId) } 40 | Out-Null
        $icon = Wait-Until 'значок после обновления' { Find-Tray } 15
        if ($icon) {
            [Probe]::Click($icon[0], $icon[1], $false) | Out-Null
            Wait-Until 'окно значка после обновления' { [Probe]::FindForm((Get-UI).ProcessId) } 10 | Out-Null
            Start-Sleep 1
            [Probe]::Corner(520, 360, "$Out\tray-after-update.png") | Out-Null
            [Probe]::Chord([byte[]]@(0x1B)) | Out-Null
        }
        Test-Step 'после обновления панель знает, когда компьютер включён' ((Get-Page "/devices/$device") -match 'Сегодня работал')
        [Probe]::Open($c.Window) | Out-Null
    }
    Test-Step 'данные и вход сохранились' ((Get-Page '/').Contains('Компьютер Пети'))
    # Как браузер по http://IP: без Sec-Fetch-Site, зато с Origin. Саму панель в браузере проходит panel.mjs
    $policy = (Invoke-WebRequest -UseBasicParsing "$base/login").Headers['Referrer-Policy']
    $r = Read-Answer (Invoke-WebRequest -UseBasicParsing -Method Post -Headers @{ Origin = $base } -Body @{ password = '20262026' } "$base/login" -SessionVariable other)
    Test-Step 'вход из браузера по адресу в сети' ($policy -eq 'same-origin' -and $r.Contains('Компьютер Пети')) $policy
    Send-Command $c 'powershell -ExecutionPolicy Bypass -File .\install-server.ps1 -ChangePassword'
    Start-Sleep 5; Send-Keys '20272027'; Send-Enter; Start-Sleep 1; Send-Keys '20272027'; Send-Enter
    Wait-Until 'пароль сменился' { $r = Invoke-WebRequest -UseBasicParsing -Method Post -Body @{ password = '20272027' } "$base/login" -SessionVariable script:web; (Read-Answer $r) -match 'Компьютер Пети' } 20 | Out-Null

    # Копия данных, команды из руководства
    Send-Command $c "Stop-ScheduledTask 'Zontik Server'; Start-Sleep 2; Copy-Item -Recurse 'C:\Program Files\Zontik Server\data' `"C:\Zontik-copy-`$(Get-Date -Format yyyy-MM-dd)`"; Start-ScheduledTask 'Zontik Server'"
    Wait-Until 'копия данных сделана' { (Get-Item 'C:\Zontik-copy-*\zontik.db').Length -gt 0 } 20 | Out-Null
    Wait-Until 'после копии сервер работает' { (Get-Page '/').Contains('Компьютер Пети') } 30 | Out-Null

    # Удаление и установка заново: ставится уже новый комплект
    $gone = { -not (Get-ScheduledTask -TaskName 'Zontik Server' -ErrorAction SilentlyContinue) -and -not (Get-Process zontik-server -ErrorAction SilentlyContinue) -and -not (Get-NetFirewallRule -DisplayName 'Zontik Server' -ErrorAction SilentlyContinue) }
    $childGone = { -not (Get-Service Zontik -ErrorAction SilentlyContinue) -and -not (Test-Path 'C:\Program Files\Zontik') }
    Stop-Process -Id $c.Id -Force
    $c = Open-Console 'C:\Zontik-new\child'
    Send-Command $c '.\zontik-launcher.exe uninstall'
    Wait-Until 'агент удалён' $childGone 60 | Out-Null
    Send-Command $c 'cd ..\server; powershell -ExecutionPolicy Bypass -File .\install-server.ps1 -Uninstall'
    Wait-Until 'сервер убран' $gone 40 | Out-Null
    Test-Step 'данные остались' (Test-Path 'C:\Program Files\Zontik Server\data\zontik.db')
    Start-Sleep 2
    Send-Command $c 'powershell -ExecutionPolicy Bypass -File .\install-server.ps1 -Uninstall -RemoveData'
    Wait-Until 'сервер удалён с данными' { -not (Test-Path 'C:\Program Files\Zontik Server') } 40 | Out-Null
    Start-Sleep 2
    Save-Window $c.Window 'uninstall'

    # Чистая установка по руководству: порт по Enter
    Stop-Process -Id $c.Id -Force
    $c = Open-Console 'C:\Zontik-new\server'
    Install-Server $c @('') '20282028' $base
    Start-Sleep 3
    Save-Window $c.Window 'server-done'
    Test-Step 'пароль новый, данных старых нет' (-not (Send-Form '/login' @{ password = '20282028' }).Contains('Компьютер Пети'))
    Send-Command $c 'cd ..\child'
    Install-Child $c 'агент подключён после установки заново'

    # Компьютер удалили из панели, а Zontik на нём остался: та же команда подключает заново
    $old = [regex]::Match((Get-Page '/'), '/devices/([\w-]+)"').Groups[1].Value
    Test-Step 'удаление переспрашивает' ((Get-Page "/devices/$old/delete").Contains('Да, удалить') -and (Get-Page '/').Contains($old))
    Send-Form "/devices/$old/delete" @{} | Out-Null
    $pid0 = (Get-Process zontik-launcher).Id
    Install-Child $c 'удалённый из панели компьютер подключён заново' 'Компьютер Пети 2'
    Start-Sleep 2
    Save-Window $c.Window 'child-again'
    Test-Step 'служба при этом перезапущена, а не переустановлена' ((Get-Process zontik-launcher).Id -ne $pid0 -and (Get-Service Zontik).StartType -eq 'Automatic')

    # Как делают руками: остановили службу и удалили папки. Установка убирает остатки сама
    Stop-Service Zontik; Start-Sleep 2; Get-Process zontik-* | Where-Object Name -ne 'zontik-server' | Stop-Process -Force
    Remove-Item -Recurse -Force 'C:\Program Files\Zontik'
    Install-Child $c 'установка поверх службы без папки' 'Компьютер Пети 3'
    Stop-Service Zontik; & sc.exe delete Zontik | Out-Null
    Wait-Until 'служба удалена руками, папка осталась' { -not (Get-Service Zontik -ErrorAction SilentlyContinue) -and (Test-Path 'C:\Program Files\Zontik') } 20 | Out-Null
    Install-Child $c 'установка поверх папки без службы' 'Компьютер Пети 4'
    Send-Command $c '.\zontik-launcher.exe uninstall'
    Wait-Until 'агент удалён и после этого' $childGone 60 | Out-Null
    Stop-ScheduledTask 'Zontik Server'; Get-Process zontik-server -ErrorAction SilentlyContinue | Stop-Process -Force; Start-Sleep 2
    Remove-Item -Recurse -Force 'C:\Program Files\Zontik Server'
    Send-Command $c 'cd ..\server'
    # Занятый порт не берёт, свой берёт
    $busy = New-Object Net.Sockets.TcpListener ([Net.IPAddress]::Loopback, 8090); $busy.Start()
    Install-Server $c @('8090', '8091') '20292029' 'http://192.168.1.50:8091'
    $busy.Stop()
    Start-Sleep 2
    Save-Window $c.Window 'server-port'
    $base = 'http://192.168.1.50:8091'
    Test-Step 'правило брандмауэра на свой порт' ((Get-NetFirewallRule -DisplayName 'Zontik Server' | Get-NetFirewallPortFilter).LocalPort -eq '8091')
    Test-Step 'сервер встал после ручного удаления' (-not (Send-Form '/login' @{ password = '20292029' }).Contains('name="password"'))
    Send-Command $c 'cd ..\child'
    Install-Child $c 'агент подключён после ручного удаления'

    # Смена порта сохраняет данные
    Send-Command $c 'cd ..\server; powershell -ExecutionPolicy Bypass -File .\install-server.ps1 -Port 8092'
    Wait-Until 'порт сменился, пароль прежний' { (Read-Answer (Invoke-WebRequest -UseBasicParsing -Method Post -Body @{ password = '20292029' } 'http://192.168.1.50:8092/login' -SessionVariable other)).Contains('Компьютер Пети') } 60 | Out-Null
    Start-Sleep 2
    Save-Window $c.Window 'server-moved'
    # Адрес сменился: компьютер ребёнка подключается заново той же командой, без удаления
    $base = 'http://192.168.1.50:8092'
    Send-Form '/login' @{ password = '20292029' } | Out-Null
    Send-Command $c 'cd ..\child'
    Install-Child $c 'после смены порта подключён заново' 'Компьютер Пети 5'
} catch {
    Test-Step 'сценарий дошёл до конца' $false ("$_ " + $_.InvocationInfo.PositionMessage)
    [Probe]::Shot("$Out\failure.png") | Out-Null
} finally {
    Copy-Item 'C:\Program Files\Zontik Server\data\server.log', 'C:\Program Files\Zontik\data\*.log' $Out -ErrorAction SilentlyContinue
    Write-Log "ИТОГ: хорошо $script:good, плохо $script:bad"
}
