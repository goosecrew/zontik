# Проверка Zontik под настоящей службой. Запускается внутри Windows Sandbox: ставит
# службу, закрывает экран, устраивает сбои и удаляет всё за собой.
# С -Local идёт на обычном компьютере без установки службы и без блокировки.
param([switch]$Local, [string]$Bin = 'C:\zontik', [string]$Out = 'C:\results', [int]$Restarts = 1)
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
[Console]::OutputEncoding = [Text.Encoding]::UTF8

$admin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
if (-not $Local) {
    if ($env:USERNAME -ne 'WDAGUtilityAccount') { throw 'Без -Local запускайте только внутри Windows Sandbox.' }
    if (-not $admin) {
        Start-Process powershell -Verb RunAs -ArgumentList "-NoExit -NoProfile -ExecutionPolicy Bypass -File `"$PSCommandPath`""
        exit
    }
}
$work = Join-Path $env:TEMP ('zontik-check-' + $PID)
$root = 'C:\Program Files\Zontik'
$base = 'http://localhost:18080'
$log = Join-Path $Out 'log.txt'
New-Item -ItemType Directory -Force $work, $Out | Out-Null
[IO.File]::WriteAllText($log, '')
$script:good = 0; $script:bad = 0

function Write-Log($text) {
    $line = (Get-Date -Format 'HH:mm:ss') + ' ' + $text
    Write-Host $line
    [IO.File]::AppendAllText($log, $line + "`r`n")
}
function Test-Step($what, $ok, $more = '') {
    if ($ok) { $script:good++; Write-Log "OK    $what $more" } else { $script:bad++; Write-Log "ПЛОХО $what $more" }
}
function Wait-Until($what, [scriptblock]$test, $limit = 60) {
    $clock = [Diagnostics.Stopwatch]::StartNew()
    while ($clock.Elapsed.TotalSeconds -lt $limit) {
        try { $r = & $test } catch { $r = $null }
        if ($r) { Test-Step $what $true ('за {0:N1} с' -f $clock.Elapsed.TotalSeconds); return $r }
        Start-Sleep -Milliseconds 100
    }
    Test-Step $what $false "не дождался за $limit с"
}
function Read-Answer($r) { [Text.Encoding]::UTF8.GetString($r.RawContentStream.ToArray()) }
function Get-Page($path) { Read-Answer (Invoke-WebRequest -UseBasicParsing -WebSession $web -TimeoutSec 10 ($base + $path)) }
function Send-Form($path, $form) { Read-Answer (Invoke-WebRequest -UseBasicParsing -WebSession $web -TimeoutSec 10 -Method Post -Body $form ($base + $path)) }
function Get-Text($html) { ($html -replace '<[^>]+>', ' ' -replace '\s+', ' ').Trim() }
function Get-Procs($name) { @(Get-CimInstance Win32_Process -Filter "Name='$name.exe'") }
function Get-User {
    foreach ($m in [regex]::Matches((Get-Page "/devices/$device"), '(?s)<div id="u-(S-1-[\d-]+)" data-live>(.*?)</div>')) {
        if ($m.Groups[2].Value.Contains('сейчас за компьютером')) { return @{ Sid = $m.Groups[1].Value; Text = Get-Text $m.Groups[2].Value } }
    }
}
function Get-App($exe) {
    # Блок ограниченной программы на странице: состояние и использованное время
    foreach ($part in ((Get-Page "/devices/$device") -split '<div class="app">' | Select-Object -Skip 1)) {
        if ($part -match ('value="[^"]*\\' + [regex]::Escape($exe) + '"')) { return Get-Text ([regex]::Match($part, '(?s)data-live>(.*?)</div>').Groups[1].Value) }
    }
}
function Set-App($action, $form) { Send-Form "/devices/$device/users/$sid/apps$action" $form | Out-Null }
function Save-Shot($name) { $e = [Probe]::Shot("$Out\$name.png"); if ($e) { Write-Log "снимок: $e" } }
function Open-Window($name, $start) {
    # Через Проводник: так программа запускается с обычными правами, как у ребёнка
    Start-Process explorer.exe $start
    $h = Wait-Until "$name запущен" { $w = [Probe]::Find($name, 0); if ($w) { $w } } 30
    if ($h) { [Probe]::Open($h) | Out-Null }
    $h
}
function Set-Rules($form) { Send-Form "/devices/$device/users/$sid/settings" $form | Out-Null }

# Окна и клавиши: рабочий стол привязан к потоку, поэтому каждое действие идёт в своём
# потоке, переведённом на тот стол, который сейчас на экране.
Add-Type -ReferencedAssemblies System.Drawing, System.Windows.Forms -TypeDefinition @'
using System; using System.Collections.Generic; using System.Diagnostics; using System.Drawing;
using System.Runtime.InteropServices; using System.Text; using System.Threading;
public static class Probe {
    [DllImport("user32.dll")] static extern IntPtr OpenInputDesktop(uint f, bool i, uint a);
    [DllImport("user32.dll", CharSet = CharSet.Unicode)] static extern bool GetUserObjectInformationW(IntPtr h, int n, StringBuilder b, int s, out int need);
    [DllImport("user32.dll")] static extern bool CloseDesktop(IntPtr h);
    [DllImport("user32.dll")] static extern bool SetThreadDesktop(IntPtr h);
    [DllImport("user32.dll")] static extern void keybd_event(byte vk, byte scan, uint flags, UIntPtr x);
    public static string Input() {
        IntPtr h = OpenInputDesktop(0, false, 1);
        if (h == IntPtr.Zero) return "secure";
        StringBuilder b = new StringBuilder(256); int n;
        GetUserObjectInformationW(h, 2, b, 512, out n); CloseDesktop(h);
        return b.ToString();
    }
    static string On(ThreadStart f) {
        string error = "";
        Thread t = new Thread(delegate() {
            IntPtr h = OpenInputDesktop(0, false, 0x10000000);
            try { if (h == IntPtr.Zero || !SetThreadDesktop(h)) error = "нет доступа к столу"; else f(); } catch (Exception e) { error = e.Message; }
        });
        t.SetApartmentState(ApartmentState.MTA); t.Start(); t.Join(); return error;
    }
    public static string Chord(byte[] keys) {
        return On(delegate {
            foreach (byte k in keys) { keybd_event(k, 0, 0, UIntPtr.Zero); Thread.Sleep(30); }
            for (int i = keys.Length - 1; i >= 0; i--) { keybd_event(keys[i], 0, 2, UIntPtr.Zero); Thread.Sleep(30); }
        });
    }
    [DllImport("user32.dll")] static extern bool SetProcessDPIAware();
    public static string Shot(string path) {
        SetProcessDPIAware(); // иначе при масштабе 125% в снимок попадёт только часть экрана
        return On(delegate {
            Rectangle r = System.Windows.Forms.Screen.PrimaryScreen.Bounds;
            using (Bitmap b = new Bitmap(r.Width, r.Height)) using (Graphics g = Graphics.FromImage(b)) { g.CopyFromScreen(r.Location, Point.Empty, r.Size); b.Save(path); }
        });
    }
    [DllImport("user32.dll")] static extern IntPtr GetForegroundWindow();
    [DllImport("user32.dll")] static extern uint GetWindowThreadProcessId(IntPtr h, out uint pid);
    [DllImport("user32.dll", CharSet = CharSet.Unicode)] static extern int GetClassNameW(IntPtr h, StringBuilder b, int n);
    [DllImport("user32.dll")] static extern bool GetGUIThreadInfo(uint thread, ref GuiInfo i);
    [DllImport("user32.dll")] static extern short GetAsyncKeyState(int vk);
    [DllImport("user32.dll")] static extern IntPtr SendMessageTimeoutW(IntPtr h, uint m, IntPtr w, IntPtr l, uint f, uint ms, out IntPtr r);
    [StructLayout(LayoutKind.Sequential)] struct GuiInfo { public int Size, Flags; public IntPtr Active, Focus, Capture, Menu, Move, Caret; public int L, T, R, B; }
    static string Window(IntPtr h) {
        if (h == IntPtr.Zero) return "нет";
        uint pid; GetWindowThreadProcessId(h, out pid);
        StringBuilder b = new StringBuilder(256); GetClassNameW(h, b, 256);
        try { return b + " (" + Process.GetProcessById((int)pid).ProcessName + ")"; } catch (ArgumentException) { return b.ToString(); }
    }
    static IntPtr Focused(ref string s) {
        GuiInfo g = new GuiInfo(); g.Size = Marshal.SizeOf(g);
        bool ok = GetGUIThreadInfo(0, ref g);
        s += "активное " + Window(GetForegroundWindow()) + ", фокус " + (ok ? Window(g.Focus) : "неизвестен");
        foreach (int k in new int[] { 0x10, 0x11, 0x12, 0x5B, 0x5C }) if (GetAsyncKeyState(k) < 0) s += ", зажата " + k.ToString("X");
        return ok ? g.Focus : IntPtr.Zero;
    }
    // Typing печатает три цифры, смотрит, попали ли они в поле, и стирает. Пусто, если попали.
    public static string Typing() {
        string s = ""; bool typed = false;
        string e = On(delegate {
            Focused(ref s);
            foreach (byte k in new byte[] { 0x32, 0x34, 0x36 }) { keybd_event(k, 0, 0, UIntPtr.Zero); Thread.Sleep(30); keybd_event(k, 0, 2, UIntPtr.Zero); Thread.Sleep(30); }
            Thread.Sleep(200);
            s += "; после: ";
            IntPtr n, h = Focused(ref s);
            typed = h != IntPtr.Zero && SendMessageTimeoutW(h, 0xE, IntPtr.Zero, IntPtr.Zero, 2, 1000, out n) != IntPtr.Zero && n.ToInt64() == 3;
            for (int i = 0; i < 3; i++) { keybd_event(8, 0, 0, UIntPtr.Zero); Thread.Sleep(30); keybd_event(8, 0, 2, UIntPtr.Zero); Thread.Sleep(30); }
        });
        return e != "" ? e : typed ? "" : s;
    }
    delegate bool EnumProc(IntPtr h, IntPtr arg);
    [DllImport("user32.dll")] static extern bool EnumWindows(EnumProc f, IntPtr arg);
    [DllImport("user32.dll")] static extern bool EnumChildWindows(IntPtr parent, EnumProc f, IntPtr arg);
    [DllImport("user32.dll")] static extern bool IsWindowVisible(IntPtr h);
    [DllImport("user32.dll")] static extern bool IsIconic(IntPtr h);
    [DllImport("user32.dll")] static extern IntPtr GetWindow(IntPtr h, uint what);
    [DllImport("user32.dll")] static extern bool ShowWindow(IntPtr h, int how);
    [DllImport("user32.dll")] static extern bool SetForegroundWindow(IntPtr h);
    static string NameOf(IntPtr h) {
        uint pid; GetWindowThreadProcessId(h, out pid);
        try { return Process.GetProcessById((int)pid).ProcessName.ToLowerInvariant(); } catch (ArgumentException) { return ""; }
    }
    // Find: главное окно программы, у программ из Store это рамка. 0, если окна нет.
    public static long Find(string name, int only) {
        long found = 0;
        On(delegate {
            EnumWindows(delegate(IntPtr h, IntPtr a) {
                uint pid; GetWindowThreadProcessId(h, out pid);
                if (!IsWindowVisible(h) || GetWindow(h, 4) != IntPtr.Zero || (only != 0 && pid != only)) return true;
                StringBuilder k = new StringBuilder(256); GetClassNameW(h, k, 256);
                // Сразу после запуска окно программы из Store ещё не вставлено в рамку, ждём рамку
                bool hit = NameOf(h) == name && k.ToString() != "Windows.UI.Core.CoreWindow";
                if (!hit && NameOf(h) == "applicationframehost") EnumChildWindows(h, delegate(IntPtr c, IntPtr b) { hit = NameOf(c) == name; return !hit; }, IntPtr.Zero);
                if (hit) found = h.ToInt64();
                return !hit;
            }, IntPtr.Zero);
        });
        return found;
    }
    public static string About(long h) {
        string s = Window(new IntPtr(h)) + (IsWindowVisible(new IntPtr(h)) ? ", видно" : ", не видно") + (Hidden(h) ? ", свёрнуто" : ", развёрнуто") + "; ";
        On(delegate { Focused(ref s); });
        return s;
    }
    public static bool Hidden(long h) { return IsIconic(new IntPtr(h)); }
    // Open разворачивает окно и выводит вперёд, как щелчок по панели задач.
    public static string Open(long h) {
        return On(delegate {
            ShowWindow(new IntPtr(h), 9);
            keybd_event(0x12, 0, 0, UIntPtr.Zero); SetForegroundWindow(new IntPtr(h)); keybd_event(0x12, 0, 2, UIntPtr.Zero);
        });
    }
    static volatile bool run; static Thread sampler; static Dictionary<string, double> seen;
    public static void Start() {
        seen = new Dictionary<string, double>(); run = true;
        sampler = new Thread(delegate() {
            Stopwatch w = Stopwatch.StartNew(); double last = 0;
            while (run) { string n = Input(); Thread.Sleep(10); double now = w.Elapsed.TotalSeconds; double v; seen.TryGetValue(n, out v); seen[n] = v + now - last; last = now; }
        });
        sampler.Start();
    }
    public static Dictionary<string, double> Stop() { run = false; sampler.Join(); return seen; }
}
'@
function Test-Locked { [Probe]::Input().StartsWith('zontik-lock-') }

$server = $null; $runner = $null; $installed = $false
try {
    Write-Log ("Windows " + [Environment]::OSVersion.Version + ", пользователь $env:USERNAME, администратор: $admin, на экране: " + [Probe]::Input())
    # С двумя раскладками Windows показывает индикатор языка, и он умеет забирать клавиатуру
    if ($env:USERNAME -eq 'WDAGUtilityAccount') { Set-WinUserLanguageList en-US, ru-RU -Force; Start-Sleep 2 }
    Write-Log ('раскладки: ' + (@(Get-WinUserLanguageList | ForEach-Object { $_.LanguageTag }) -join ', '))
    try { $d = Get-MpComputerStatus; Write-Log "Defender: $($d.AMRunningMode), в реальном времени: $($d.RealTimeProtectionEnabled)" } catch { Write-Log 'Defender: не отвечает' }

    Copy-Item "$Bin\server.exe", "$Bin\zontik-launcher.exe" $work
    New-Item -ItemType Directory "$work\releases" | Out-Null
    Copy-Item -Recurse "$Bin\releases\0.1.0" "$work\releases\0.1.0"
    cmd /c "echo zontik-test| `"$work\server.exe`" set-password -data `"$work\db`"" | Out-Null
    $server = Start-Process "$work\server.exe" -PassThru -WindowStyle Hidden -RedirectStandardError "$Out\server.log" -ArgumentList "-data `"$work\db`" -releases `"$work\releases`" -addr 127.0.0.1:18080 -url $base"
    Wait-Until 'сервер отвечает' { Invoke-WebRequest -UseBasicParsing "$base/login" -SessionVariable script:web } 20 | Out-Null
    Send-Form '/login' @{ password = 'zontik-test' } | Out-Null
    Send-Form '/code' @{ code = '246810' } | Out-Null
    $code = [regex]::Match((Send-Form '/devices' @{ name = 'Sandbox' }), '\b[A-Z0-9]{4}-[A-Z0-9]{4}\b').Value
    $launcher = "$work\zontik-launcher.exe"

    if ($Local) {
        & $launcher enroll -data "$work\data" -server $base -code $code | ForEach-Object { Write-Log "  $_" }
        Test-Step 'подключение' ($LASTEXITCODE -eq 0) "код $LASTEXITCODE"
        $runner = Start-Process $launcher -PassThru -WindowStyle Hidden -RedirectStandardError "$Out\service.log" -ArgumentList "run -data `"$work\data`""
    } else {
        & $launcher install -server $base -code $code | ForEach-Object { Write-Log "  $_" }
        Test-Step 'установка' ($LASTEXITCODE -eq 0) "код $LASTEXITCODE"
        $installed = $true
        $s = Get-CimInstance Win32_Service -Filter "Name='Zontik'"
        Test-Step 'служба работает' ($s.State -eq 'Running' -and $s.StartMode -eq 'Auto' -and $s.StartName -eq 'LocalSystem') "$($s.State) $($s.StartMode) $($s.StartName)"
    }

    $device = [regex]::Match((Get-Page '/'), '/devices/([\w-]+)"').Groups[1].Value
    $user = Wait-Until 'компьютер на связи' { Get-User }
    $sid = $user.Sid
    Test-Step 'без контроля окон нет' (@(Get-CimInstance Win32_Process -Filter "Name like 'zontik-ui%'").Count -eq 0)
    Set-Rules @{ managed = '1'; reset = '4' }
    function Get-UI { Get-CimInstance Win32_Process -Filter "Name like 'zontik-ui%'" | Select-Object -First 1 }
    $ui = Wait-Until 'окна запущены' { Get-UI }
    $agent = (Get-Procs 'zontik-agent')[0]
    Test-Step 'окна запустил агент' ($ui.ParentProcessId -eq $agent.ProcessId) "сеанс агента $($agent.SessionId), окон $($ui.SessionId)"

    if (-not $Local) {
        # Тот же пользователь, но без прав администратора.
        $res = 'C:\Users\Public\zontik-restricted.txt'
        cmd /c "runas /trustlevel:0x20000 `"powershell -NoProfile -ExecutionPolicy Bypass -File $Bin\restricted.ps1 $($ui.ProcessId)`"" | Out-Null
        if (Wait-Until 'проверка без прав администратора прошла' { (Test-Path $res) -and (Get-Content $res -Encoding UTF8) -contains 'конец' } 40) {
            foreach ($l in Get-Content $res -Encoding UTF8) { if ($l -ne 'конец') { Test-Step $l.Substring(2) ($l[0] -eq '+') } }
        }
        Test-Step 'окна после этого живы' ((Get-UI).ProcessId -eq $ui.ProcessId)
    }

    Copy-Item -Recurse "$Bin\releases\0.2.0" "$work\next"
    Move-Item "$work\next" "$work\releases\0.2.0"
    Wait-Until 'обновление до 0.2.0' { (Get-Page "/devices/$device").Contains('0.2.0') } 120 | Out-Null
    $ui = Wait-Until 'окна новой версии' { $n = Get-UI; if ($n -and $n.ProcessId -ne $ui.ProcessId) { $n } }

    if (-not $Local) {
        # Программы. Сначала клавиша, чтобы время не считалось простоем.
        [Probe]::Chord([byte[]]@(0x10)) | Out-Null
        $sys = "$env:WINDIR\System32"
        $pad = Open-Window 'notepad' "$sys\notepad.exe"
        $padId = (Get-Procs 'notepad')[0].ProcessId
        Wait-Until 'панель заметила программу' { (Get-Page "/devices/$device") -match '<option value="[^"]*\\notepad\.exe"' } 40 | Out-Null
        Set-App '' @{ path = "$sys\notepad.exe"; banned = '1' }
        Wait-Until 'запрещённая программа свёрнута' { [Probe]::Hidden($pad) } 30 | Out-Null
        Start-Sleep 1
        Save-Shot 'app-banned'
        [Probe]::Open($pad) | Out-Null
        Wait-Until 'развернули снова: опять свёрнута' { [Probe]::Hidden($pad) } 5 | Out-Null
        Start-Sleep 1
        $e = [Probe]::Typing()
        Test-Step 'код в окне программы печатается' (-not $e) $e
        $strong = Start-Process "$sys\notepad.exe" -PassThru
        Start-Sleep 4
        $w = [Probe]::Find('notepad', $strong.Id)
        Write-Log ('для сведения: запрещённая программа от администратора ' + $(if (-not $w) { 'без окна' } elseif ([Probe]::Hidden($w)) { 'тоже свёрнута' } else { 'НЕ свёрнута' }))
        Stop-Process -Id $strong.Id -Force
        [Probe]::Open($pad) | Out-Null
        Wait-Until 'окно программы снова закрыто' { [Probe]::Hidden($pad) } 5 | Out-Null
        Start-Sleep 1
        foreach ($k in 0x32, 0x34, 0x36, 0x38, 0x31, 0x30, 0x0D) { [Probe]::Chord([byte[]]@($k)) | Out-Null }
        Wait-Until 'код продлил программу' { (Get-App 'notepad.exe') -match 'продление' } 30 | Out-Null
        [Probe]::Open($pad) | Out-Null
        Start-Sleep 3
        Test-Step 'после продления программа открыта' (-not [Probe]::Hidden($pad)) (Get-App 'notepad.exe')
        Test-Step 'программа не завершалась' ((Get-Procs 'notepad' | ForEach-Object { $_.ProcessId }) -contains $padId)

        $paint = Open-Window 'mspaint' "$sys\mspaint.exe"
        Set-App '' @{ path = "$sys\mspaint.exe"; minutes = '1' }
        Wait-Until 'лимит вышел, идут 10 минут на завершение' { (Get-App 'mspaint.exe') -match 'завершение' } 110 | Out-Null
        Test-Step 'в эти минуты программа открыта' (-not [Probe]::Hidden($paint)) (Get-App 'mspaint.exe')
        Save-Shot 'app-grace'
        Set-App '/extend' @{ path = "$sys\mspaint.exe"; kind = 'limit'; minutes = '30' }
        Wait-Until 'лимит программы увеличен из панели' { (Get-App 'mspaint.exe') -match '^\S.* осталось (29|30) мин' -and (Get-App 'mspaint.exe') -notmatch 'завершение' } 30 | Out-Null

        $set = Open-Window 'systemsettings' 'ms-settings:about'
        if ($set) {
            $path = Wait-Until 'программа из Store узнана' { $m = [regex]::Match((Get-Page "/devices/$device"), '(?i)<option value="([^"]*\\SystemSettings\.exe)"'); if ($m.Success) { $m.Groups[1].Value } } 40
            if ($path) {
                Set-App '' @{ path = $path; banned = '1' }
                if (-not (Wait-Until 'программа из Store свёрнута' { [Probe]::Hidden($set) } 30)) {
                    Write-Log ('  окно: ' + [Probe]::About($set) + '; в панели: ' + (Get-App 'SystemSettings.exe'))
                    Save-Shot 'app-store'
                }
                [Probe]::Open($set) | Out-Null
                Wait-Until 'программа из Store не открывается снова' { [Probe]::Hidden($set) } 5 | Out-Null
            }
        }
        foreach ($n in 'notepad', 'mspaint', 'systemsettings') { Get-Procs $n | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue } }

        # Кнопка в панели: закрыть, открыть, а код открывает только на время
        function Set-Lock($on) { Send-Form "/devices/$device/users/$sid/lock" @{ locked = $on } | Out-Null }
        Set-Lock '1'
        Wait-Until 'панель закрыла компьютер' { Test-Locked } 20 | Out-Null
        Start-Sleep 1
        Save-Shot 'panel-lock'
        Wait-Until 'панель видит, что закрыт' { (Get-User).Text.Contains('закрыт из панели') } 20 | Out-Null
        Stop-Service Zontik; Start-Service Zontik
        Wait-Until 'после перезапуска службы закрыт снова' { Test-Locked } 40 | Out-Null
        Start-Sleep 2
        foreach ($k in 0x32, 0x34, 0x36, 0x38, 0x31, 0x30, 0x0D) { [Probe]::Chord([byte[]]@($k)) | Out-Null }
        Wait-Until 'код открыл закрытый из панели' { [Probe]::Input() -eq 'Default' } 15 | Out-Null
        Wait-Until 'панель предупреждает, что закроется снова' { (Get-Page "/devices/$device").Contains('закроется снова') } 20 | Out-Null
        Set-Lock '1'
        Wait-Until 'повторное нажатие отменило продление' { Test-Locked } 20 | Out-Null
        Set-Lock '0'
        Wait-Until 'панель открыла компьютер' { [Probe]::Input() -eq 'Default' } 20 | Out-Null
        Start-Sleep 2
        Test-Step 'компьютер остался открытым' ([Probe]::Input() -eq 'Default') ([Probe]::Input())

        $now = Get-Date
        Set-Rules @{ managed = '1'; reset = '4'; from = $now.AddHours(2).ToString('HH:mm'); to = $now.AddHours(3).ToString('HH:mm') }
        Wait-Until 'экран закрыт' { Test-Locked } 40 | Out-Null
        Start-Sleep 1
        $e = [Probe]::Shot("$Out\lock.png"); if ($e) { Write-Log "снимок: $e" }

        [Probe]::Start()
        # Win; Win+Tab; Win+Ctrl+D; Alt+Tab; Win+D; Ctrl+Shift+Esc; Alt+F4; Win+S
        foreach ($k in @(@(0x5B), @(0x5B, 9), @(0x5B, 0x11, 0x44), @(0x12, 9), @(0x5B, 0x44), @(0x11, 0x10, 0x1B), @(0x12, 0x73), @(0x5B, 0x53))) {
            $e = [Probe]::Chord([byte[]]$k); if ($e) { Write-Log "клавиши: $e" }
            Start-Sleep -Milliseconds 1200
        }
        $seen = [Probe]::Stop()
        $text = ($seen.GetEnumerator() | ForEach-Object { '{0} {1:N1} с' -f $_.Key, $_.Value }) -join ', '
        Test-Step 'клавиши не открыли обычный стол' (-not $seen.ContainsKey('Default')) $text
        $e = [Probe]::Shot("$Out\lock-after-keys.png"); if ($e) { Write-Log "снимок: $e" }

        # Сбои при закрытом экране: блокировка должна вернуться сама.
        $faults = @(
            @('упали окна', { taskkill /F /PID (Get-UI).ProcessId }, 40),
            @('упал агент', { taskkill /F /PID (Get-Procs 'zontik-agent')[0].ProcessId }, 60),
            @('упала служба', { taskkill /F /PID (Get-Procs 'zontik-launcher')[0].ProcessId }, 60))
        foreach ($f in $faults) {
            $old = (Get-UI).ProcessId
            & $f[1] | Out-Null
            Wait-Until "$($f[0]): блокировка вернулась" { $n = Get-UI; $n -and $n.ProcessId -ne $old -and [Probe]::Input() -eq "zontik-lock-$($n.ProcessId)" } $f[2] | Out-Null
            Start-Sleep 2
        }
        Stop-Service Zontik
        Wait-Until 'служба остановлена: обычный стол вернулся' { [Probe]::Input() -eq 'Default' } 15 | Out-Null
        Start-Service Zontik
        Wait-Until 'служба запущена: экран снова закрыт' { Test-Locked } 40 | Out-Null
        Start-Sleep 2
        $lost = @([Probe]::Typing() | Where-Object { $_ })
        for ($n = 1; $n -lt $Restarts; $n++) {
            Stop-Service Zontik; Start-Service Zontik
            for ($w = 0; $w -lt 200 -and -not (Test-Locked); $w++) { Start-Sleep -Milliseconds 100 }
            Start-Sleep 2
            $e = [Probe]::Typing()
            if ($e) { $lost += "$n) $e"; Start-Sleep 3; $e = [Probe]::Typing(); $lost += "   через 3 с: " + $(if ($e) { $e } else { 'печатается' }) }
        }
        Test-Step "после перезапуска службы код печатается ($Restarts)" (-not $lost) ($lost -join "`n")

        $zero = [byte[]](0x30, 0x30, 0x30, 0x30)
        foreach ($k in $zero) { [Probe]::Chord([byte[]]@($k)) | Out-Null }
        [Probe]::Chord([byte[]]@(0x0D)) | Out-Null
        Wait-Until 'неверный код попал в журнал' { (Get-Page '/journal').Contains('неверный код') } 30 | Out-Null
        Test-Step 'после неверного кода экран закрыт' (Test-Locked)
        $e = [Probe]::Shot("$Out\wrong-code.png"); if ($e) { Write-Log "снимок: $e" }
        foreach ($k in 0x32, 0x34, 0x36, 0x38, 0x31, 0x30) { [Probe]::Chord([byte[]]@($k)) | Out-Null }
        [Probe]::Chord([byte[]]@(0x0D)) | Out-Null
        Wait-Until 'верный код открыл экран' { [Probe]::Input() -eq 'Default' } 15 | Out-Null
        Start-Sleep 2 # сторож мог принять обычный стол за чужой и закрыть экран снова
        Test-Step 'экран остался открытым' ([Probe]::Input() -eq 'Default') ([Probe]::Input())
        Wait-Until 'панель видит продление' { (Get-User).Text.Contains('продлени') } 30 | Out-Null
    }
    Write-Log ('журнал: ' + (Get-Text (Get-Page '/journal')))

    if (-not $Local) {
        Copy-Item "$root\data\*.log*" $Out -ErrorAction SilentlyContinue
        & $launcher uninstall | ForEach-Object { Write-Log "  $_" }
        Test-Step 'удаление' ($LASTEXITCODE -eq 0) "код $LASTEXITCODE"
        $installed = $false
        Test-Step 'следов нет' (-not (Get-Service Zontik -ErrorAction SilentlyContinue) -and -not (Test-Path $root) -and @(Get-CimInstance Win32_Process -Filter "Name like 'zontik-%'").Count -eq 0)
    }
} catch {
    Test-Step 'сценарий дошёл до конца' $false ("$_ " + $_.InvocationInfo.PositionMessage)
} finally {
    if ($installed) { Copy-Item "$root\data\*.log*" $Out -ErrorAction SilentlyContinue }
    if ($runner) { taskkill /F /T /PID $runner.Id | Out-Null }
    if ($server) { Stop-Process -Id $server.Id -Force }
    Get-WinEvent -FilterHashtable @{ LogName = 'System', 'Application'; StartTime = (Get-Date).AddMinutes(-15) } -ErrorAction SilentlyContinue |
        Where-Object { $_.Message -match 'zontik' } | ForEach-Object { "$($_.TimeCreated) $($_.ProviderName) $($_.Id) $($_.Message)" } | Out-File -Encoding utf8 "$Out\events.txt"
    if ($Local) { Start-Sleep 3; Remove-Item -Recurse -Force $work -ErrorAction SilentlyContinue }
    Write-Log "ИТОГ: хорошо $script:good, плохо $script:bad"
}
