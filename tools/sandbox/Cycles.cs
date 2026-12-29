// Играет роль агента для настоящей zontik-ui: много раз закрывает экран, жмёт клавиши,
// вводит код и засекает, через сколько вернулся обычный стол. Только для Windows
// Sandbox: cycles.exe путь\zontik-ui.exe повторы файл-итога [restart]
// restart: перед каждым повтором запускать программу окон заново.
using System;
using System.Diagnostics;
using System.IO;
using System.IO.Pipes;
using System.Runtime.InteropServices;
using System.Text;
using System.Threading;

static class Cycles
{
    [DllImport("user32.dll")] static extern IntPtr OpenInputDesktop(uint f, bool i, uint a);
    [DllImport("user32.dll", CharSet = CharSet.Unicode)] static extern bool GetUserObjectInformationW(IntPtr h, int n, StringBuilder b, int s, out int need);
    [DllImport("user32.dll")] static extern bool CloseDesktop(IntPtr h);
    [DllImport("user32.dll")] static extern bool SetThreadDesktop(IntPtr h);
    [DllImport("user32.dll")] static extern void keybd_event(byte vk, byte scan, uint flags, UIntPtr x);
    [DllImport("user32.dll")] static extern short GetAsyncKeyState(int vk);
    [DllImport("user32.dll")] static extern IntPtr GetForegroundWindow();
    [DllImport("user32.dll")] static extern uint GetWindowThreadProcessId(IntPtr h, out uint pid);
    [DllImport("user32.dll", CharSet = CharSet.Unicode)] static extern int GetClassNameW(IntPtr h, StringBuilder b, int n);
    [DllImport("user32.dll")] static extern bool GetGUIThreadInfo(uint thread, ref GuiInfo i);
    [StructLayout(LayoutKind.Sequential)]
    struct GuiInfo { public int Size, Flags; public IntPtr Active, Focus, Capture, Menu, Move, Caret; public int L, T, R, B; }

    static NamedPipeServerStream pipe;
    static StreamWriter to;
    static Process ui;
    static readonly AutoResetEvent code = new AutoResetEvent(false);
    static int started;

    static string Input()
    {
        IntPtr h = OpenInputDesktop(0, false, 1);
        if (h == IntPtr.Zero) return "защищённый экран";
        StringBuilder b = new StringBuilder(256);
        int n;
        GetUserObjectInformationW(h, 2, b, 512, out n);
        CloseDesktop(h);
        return b.ToString();
    }

    // On выполняет f на том столе, который сейчас на экране.
    static void On(ThreadStart f)
    {
        IntPtr h = IntPtr.Zero;
        bool ok = false;
        Thread t = new Thread(delegate()
        {
            h = OpenInputDesktop(0, false, 0x10000000);
            ok = h != IntPtr.Zero && SetThreadDesktop(h);
            if (ok) f();
        });
        t.SetApartmentState(ApartmentState.MTA);
        t.Start();
        t.Join();
        if (h != IntPtr.Zero) CloseDesktop(h);
        if (!ok) throw new Exception("нет доступа к столу " + Input());
    }

    static void Chord(params byte[] keys)
    {
        On(delegate
        {
            foreach (byte k in keys) { keybd_event(k, 0, 0, UIntPtr.Zero); Thread.Sleep(15); }
            for (int i = keys.Length - 1; i >= 0; i--) { keybd_event(keys[i], 0, 2, UIntPtr.Zero); Thread.Sleep(15); }
        });
    }

    static string Window(IntPtr h)
    {
        if (h == IntPtr.Zero) return "нет";
        uint pid;
        GetWindowThreadProcessId(h, out pid);
        StringBuilder b = new StringBuilder(256);
        GetClassNameW(h, b, 256);
        return b + (pid == ui.Id ? " (наше)" : " (процесс " + pid + ")");
    }

    // Focus: куда Windows сейчас отправляет клавиатуру.
    static string Focus()
    {
        string s = "";
        On(delegate
        {
            GuiInfo g = new GuiInfo();
            g.Size = Marshal.SizeOf(g);
            bool ok = GetGUIThreadInfo(0, ref g);
            s = "активное " + Window(GetForegroundWindow()) + ", фокус " + (ok ? Window(g.Focus) : "неизвестен") + ", зажаты";
            foreach (int k in new int[] { 0x10, 0x11, 0x12, 0x5B, 0x5C }) if (GetAsyncKeyState(k) < 0) s += " " + k.ToString("X");
        });
        return s;
    }

    static double Until(Func<bool> done, int limitMs)
    {
        Stopwatch w = Stopwatch.StartNew();
        while (w.ElapsedMilliseconds < limitMs) { if (done()) return w.Elapsed.TotalSeconds; Thread.Sleep(10); }
        return -1;
    }

    static void Open(string exe)
    {
        string name = "zontik-cycles-" + Process.GetCurrentProcess().Id + "-" + started++;
        NamedPipeServerStream s = new NamedPipeServerStream(name, PipeDirection.InOut, 1, PipeTransmissionMode.Byte, PipeOptions.Asynchronous);
        ui = Process.Start(exe, "-pipe " + name);
        s.WaitForConnection();
        pipe = s;
        to = new StreamWriter(s, new UTF8Encoding(false));
        to.NewLine = "\n";
        to.AutoFlush = true;
        Thread reader = new Thread(delegate()
        {
            StreamReader r = new StreamReader(s, Encoding.UTF8);
            string line;
            try { while ((line = r.ReadLine()) != null) if (line.Contains("\"code\"")) code.Set(); }
            catch (IOException) { }
            catch (ObjectDisposedException) { }
        });
        reader.IsBackground = true;
        reader.Start();
    }

    static void Close()
    {
        pipe.Close();
        if (!ui.WaitForExit(5000)) ui.Kill();
    }

    static bool Type()
    {
        code.Reset();
        foreach (byte k in new byte[] { 0x32, 0x34, 0x36 }) Chord(k);
        Chord(0x0D);
        return code.WaitOne(1000);
    }

    static int Main(string[] args)
    {
        if (Environment.UserName != "WDAGUtilityAccount") { Console.WriteLine("Только внутри Windows Sandbox."); return 2; }
        bool restart = args.Length > 3 && args[3] == "restart";
        int rounds = int.Parse(args[1]), opened = 0, stuck = 0, lost = 0;
        double worst = 0;
        string notes = "";
        byte[][] keys = { new byte[] { 0x5B, 9 }, new byte[] { 0x5B }, new byte[] { 0x5B, 0x53 }, new byte[] { 0x5B, 0x11, 0x44 }, new byte[] { 0x11, 0x10, 0x1B }, new byte[] { 0x5B, 0x44 } };
        Random random = new Random(1);
        Open(args[0]);
        for (int i = 0; i < rounds; i++)
        {
            if (restart && i > 0) { Close(); Open(args[0]); }
            to.WriteLine("{\"type\":\"state\",\"state\":\"hours\",\"opens\":\"завтра в 08:00\",\"remaining\":-1,\"has_code\":true}");
            if (Until(delegate { return Input().StartsWith("zontik-lock-"); }, 10000) < 0) { stuck++; notes += "  " + i + ": не закрылся\r\n"; continue; }
            if (!restart)
            {
                Chord(keys[i % keys.Length]);
                Chord(keys[(i + 2) % keys.Length]);
                // Win+Tab здесь работает как простой Tab и уводит фокус на кнопку, но код
                // всё равно должен попасть в поле.
            }
            Thread.Sleep(400 + random.Next(300));
            string before = Focus();
            if (!Type())
            {
                lost++;
                notes += "  " + i + ": код не дошёл; до: " + before + "; после: " + Focus() + "; ещё раз: " + (Type() ? "дошёл" : "не дошёл") + "\r\n";
            }
            to.WriteLine("{\"type\":\"result\",\"ok\":true}");
            Thread.Sleep(random.Next(300));
            to.WriteLine("{\"type\":\"state\",\"state\":\"extended\",\"remaining\":1800,\"has_code\":true}");
            double t = Until(delegate { return Input() == "Default"; }, 3000);
            // Мало увидеть обычный стол: сторож блокировки мог тут же закрыть экран снова.
            if (t >= 0) { Thread.Sleep(500); if (Input() != "Default") t = -1; }
            if (t < 0) { stuck++; notes += "  " + i + ": застрял, " + Input() + "\r\n"; continue; }
            opened++;
            worst = Math.Max(worst, t);
        }
        Close();
        File.AppendAllText(args[2], Path.GetFileName(args[0]) + (restart ? " с перезапуском" : "") + ": открылся " + opened + " из " + rounds +
            ", самое долгое " + worst.ToString("0.00") + " с, застрял " + stuck + ", код не дошёл " + lost + "\r\n" + notes);
        return 0;
    }
}
