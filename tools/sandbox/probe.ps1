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
    [DllImport("user32.dll")] static extern bool GetWindowRect(IntPtr h, int[] r);
    public static bool IsFront(long h) { bool r = false; On(delegate { r = GetForegroundWindow() == new IntPtr(h); }); return r; }
    // Yellow ищет в правом нижнем углу экрана жёлтый зонтик: кнопок трея Windows по именам не отдаёт.
    public static int[] Yellow(int w, int h) {
        SetProcessDPIAware(); int[] found = null;
        On(delegate {
            Rectangle s = System.Windows.Forms.Screen.PrimaryScreen.Bounds; long x = 0, y = 0; int n = 0;
            using (Bitmap b = new Bitmap(w, h)) using (Graphics g = Graphics.FromImage(b)) {
                g.CopyFromScreen(new Point(s.Right - w, s.Bottom - h), Point.Empty, b.Size);
                for (int i = 0; i < w; i++) for (int j = 0; j < h; j++) {
                    Color c = b.GetPixel(i, j);
                    if (Math.Abs(c.R - 243) < 14 && Math.Abs(c.G - 182) < 14 && Math.Abs(c.B - 77) < 20) { x += i; y += j; n++; }
                }
            }
            if (n > 20) found = new int[] { s.Right - w + (int)(x / n), s.Bottom - h + (int)(y / n) };
        });
        return found;
    }
    // FindForm: окно процесса, в том числе без кнопки на панели задач. 0, если окна нет.
    public static long FindForm(int pid) {
        long found = 0;
        On(delegate {
            EnumWindows(delegate(IntPtr h, IntPtr a) {
                uint p; GetWindowThreadProcessId(h, out p);
                int[] r = new int[4];
                if (p != pid || !IsWindowVisible(h) || !GetWindowRect(h, r) || r[2] - r[0] < 200 || r[3] - r[1] < 60) return true;
                found = h.ToInt64(); return false;
            }, IntPtr.Zero);
        });
        return found;
    }
    [DllImport("dwmapi.dll")] static extern int DwmGetWindowAttribute(IntPtr h, int what, int[] r, int size);
    // Crop снимает окно вместе с рамкой и небольшим полем вокруг.
    public static string Crop(long h, int pad, string path) {
        SetProcessDPIAware();
        return On(delegate {
            int[] f = new int[4]; DwmGetWindowAttribute(new IntPtr(h), 9, f, 16);
            Rectangle r = Rectangle.Intersect(Rectangle.FromLTRB(f[0] - pad, f[1] - pad, f[2] + pad, f[3] + pad), System.Windows.Forms.Screen.PrimaryScreen.Bounds);
            using (Bitmap b = new Bitmap(r.Width, r.Height)) using (Graphics g = Graphics.FromImage(b)) { g.CopyFromScreen(r.Location, Point.Empty, r.Size); b.Save(path); }
        });
    }
    // Corner снимает правый нижний угол экрана: трей и предупреждения.
    public static string Corner(int w, int h, string path) {
        SetProcessDPIAware();
        return On(delegate {
            Rectangle s = System.Windows.Forms.Screen.PrimaryScreen.Bounds;
            using (Bitmap b = new Bitmap(w, h)) using (Graphics g = Graphics.FromImage(b)) { g.CopyFromScreen(new Point(s.Right - w, s.Bottom - h), Point.Empty, b.Size); b.Save(path); }
        });
    }
    [DllImport("user32.dll")] static extern bool SetCursorPos(int x, int y);
    [DllImport("user32.dll")] static extern void mouse_event(uint f, int x, int y, uint d, UIntPtr e);
    public static string Click(int x, int y, bool right) {
        SetProcessDPIAware();
        return On(delegate { SetCursorPos(x, y); Thread.Sleep(150); mouse_event(right ? 8u : 2u, 0, 0, 0, UIntPtr.Zero); Thread.Sleep(60); mouse_event(right ? 16u : 4u, 0, 0, 0, UIntPtr.Zero); });
    }
}
'@
