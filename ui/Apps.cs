using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.Drawing;
using System.IO;
using System.Runtime.InteropServices;
using System.Text;
using System.Windows.Forms;

// AppItem: ограниченная программа, как её описал агент.
class AppItem
{
    public string Path = "", Name = "", Kind = "";
    public bool Limit; // есть дневной лимит, к нему можно прибавить
    public int Remaining = -1; // секунды, -1: без ограничений
    public override string ToString() { return Name; }
}

// Apps узнаёт, чьё окно на переднем плане, и сворачивает окна закрытых программ.
// Сами программы не завершаются.
static class Apps
{
    [DllImport("user32.dll")] static extern uint GetWindowThreadProcessId(IntPtr h, out uint pid);
    [DllImport("user32.dll", CharSet = CharSet.Unicode)] static extern int GetClassNameW(IntPtr h, StringBuilder buf, int size);
    [DllImport("user32.dll")] static extern bool IsWindowVisible(IntPtr h);
    [DllImport("user32.dll")] static extern bool IsIconic(IntPtr h);
    [DllImport("user32.dll")] static extern IntPtr GetWindow(IntPtr h, uint what);
    [DllImport("user32.dll")] static extern bool ShowWindowAsync(IntPtr h, int how);
    delegate bool EnumProc(IntPtr h, IntPtr arg);
    [DllImport("user32.dll")] static extern bool EnumWindows(EnumProc f, IntPtr arg);
    [DllImport("user32.dll")] static extern bool EnumChildWindows(IntPtr parent, EnumProc f, IntPtr arg);
    [DllImport("kernel32.dll")] static extern IntPtr OpenProcess(uint access, bool inherit, uint pid);
    [DllImport("kernel32.dll", CharSet = CharSet.Unicode)]
    static extern bool QueryFullProcessImageNameW(IntPtr h, uint flags, StringBuilder buf, ref int size);
    [DllImport("kernel32.dll")] static extern bool CloseHandle(IntPtr h);

    const uint Owner = 4, QueryLimited = 0x1000;
    const int Minimize = 6;

    static readonly uint self = (uint)Process.GetCurrentProcess().Id;
    static readonly Dictionary<string, string> names = new Dictionary<string, string>();

    static string ClassOf(IntPtr h)
    {
        StringBuilder b = new StringBuilder(256);
        GetClassNameW(h, b, b.Capacity);
        return b.ToString();
    }

    static string PathOf(uint pid)
    {
        IntPtr p = OpenProcess(QueryLimited, false, pid);
        if (p == IntPtr.Zero) return "";
        StringBuilder b = new StringBuilder(1024);
        int size = b.Capacity;
        bool ok = QueryFullProcessImageNameW(p, 0, b, ref size);
        CloseHandle(p);
        return ok ? b.ToString() : "";
    }

    // Exe: программа, которой принадлежит окно. Пусто, если это сам Windows или Zontik.
    static string Exe(IntPtr h)
    {
        uint pid;
        GetWindowThreadProcessId(h, out pid);
        if (pid == 0 || pid == self) return "";
        string kind = ClassOf(h);
        if (kind == "ApplicationFrameWindow")
        {
            // Рамку программам из Microsoft Store рисует Windows, сама программа внутри.
            uint frame = pid;
            EnumChildWindows(h, delegate(IntPtr c, IntPtr arg)
            {
                uint p;
                GetWindowThreadProcessId(c, out p);
                if (p == 0 || p == frame) return true;
                pid = p;
                return false;
            }, IntPtr.Zero);
            if (pid == frame) return "";
        }
        string path = PathOf(pid);
        // У Проводника программой считаются только папки, а не рабочий стол и панель задач.
        if (path.EndsWith(@"\explorer.exe", StringComparison.OrdinalIgnoreCase) && kind != "CabinetWClass") return "";
        return path;
    }

    public static string Foreground()
    {
        IntPtr h = Native.GetForegroundWindow();
        return h == IntPtr.Zero ? "" : Exe(h);
    }

    // NameOf: название из свойств файла, например «Google Chrome».
    public static string NameOf(string path)
    {
        if (path == "") return "";
        string name;
        if (names.TryGetValue(path, out name)) return name;
        name = "";
        try { name = (FileVersionInfo.GetVersionInfo(path).FileDescription ?? "").Trim(); }
        catch (Exception) { } // файл может быть недоступен, это не повод падать
        if (name == "") name = System.IO.Path.GetFileNameWithoutExtension(path);
        if (name.Length > 100) name = name.Substring(0, 100);
        names[path] = name;
        return name;
    }

    // Hide сворачивает все видимые окна этих программ.
    public static void Hide(ICollection<string> paths)
    {
        if (paths.Count == 0) return;
        HashSet<string> closed = new HashSet<string>(paths, StringComparer.OrdinalIgnoreCase);
        EnumWindows(delegate(IntPtr h, IntPtr arg)
        {
            if (!IsWindowVisible(h) || IsIconic(h)) return true;
            IntPtr owner = GetWindow(h, Owner);
            if (owner != IntPtr.Zero && IsWindowVisible(owner)) return true; // диалог уйдёт вместе с главным окном
            if (closed.Contains(Exe(h))) ShowWindowAsync(h, Minimize);
            return true;
        }, IntPtr.Zero);
    }
}

// AppForm: время программы вышло, её окно свёрнуто.
class AppForm : Form
{
    public readonly string App;
    public readonly CodeBox Code;
    readonly bool offscreen;

    public AppForm(AppItem app, string opens, bool hasCode, bool offscreen, Submit submit)
    {
        this.offscreen = offscreen;
        App = app.Path;
        Text = "Zontik";
        BackColor = Theme.Card;
        FormBorderStyle = FormBorderStyle.FixedDialog;
        MaximizeBox = MinimizeBox = false;
        ShowInTaskbar = false;
        TopMost = !offscreen;
        AutoSize = true;
        AutoSizeMode = AutoSizeMode.GrowAndShrink;
        Icon = Theme.TrayIcon(Theme.Accent, 32, "");
        StartPosition = offscreen ? FormStartPosition.Manual : FormStartPosition.CenterScreen;
        if (offscreen) Location = new Point(-32000, -32000);

        int width = Theme.Px(376);
        TableLayoutPanel col = Theme.Column();
        col.Padding = new Padding(Theme.Px(24), Theme.Px(20), Theme.Px(24), Theme.Px(20));
        string title = "Время программы вышло";
        if (app.Kind == "hours") title = "Сейчас программа закрыта";
        if (app.Kind == "banned") title = "Программа запрещена";
        Label head = Theme.Label(title, 16, FontStyle.Bold, Theme.Text);
        head.MaximumSize = new Size(width, 0);
        col.Controls.Add(head);
        Label name = Theme.Label(app.Name + (opens == "" ? "" : ". Откроется " + opens + "."), 12, FontStyle.Regular, Theme.Text);
        name.MaximumSize = new Size(width, 0);
        name.Margin = new Padding(0, Theme.Px(8), 0, 0);
        col.Controls.Add(name);
        Label hint = Theme.Label("Окно свёрнуто, но программа работает: ничего не потеряется." +
            (hasCode ? "" : " Добавить время можно в веб-панели."), 10, FontStyle.Regular, Theme.Muted);
        hint.MaximumSize = new Size(width, 0);
        hint.Margin = new Padding(0, Theme.Px(6), 0, Theme.Px(20));
        col.Controls.Add(hint);
        if (hasCode)
        {
            Code = new CodeBox(submit);
            Code.Choose(app);
            col.Controls.Add(Code);
        }
        Button ok = Theme.Button("Понятно", false);
        ok.Size = new Size(width, Theme.Px(44));
        ok.Click += delegate { Close(); };
        col.Controls.Add(ok);
        CancelButton = ok; // Esc; у кнопки отмены Click закрывает окно
        Controls.Add(col);
    }

    protected override bool ShowWithoutActivation { get { return offscreen; } }
}
