using System;
using System.Drawing;
using System.Drawing.Drawing2D;
using System.Drawing.Text;
using System.Runtime.InteropServices;
using System.Text;
using System.Windows.Forms;
using Microsoft.Win32;

static class Theme
{
    public static readonly Color Back = Color.FromArgb(18, 23, 31);
    public static readonly Color Card = Color.FromArgb(29, 34, 48);
    public static readonly Color Line = Color.FromArgb(48, 55, 74);
    public static readonly Color Text = Color.FromArgb(238, 241, 247);
    public static readonly Color Muted = Color.FromArgb(154, 166, 188);
    public static readonly Color Accent = Color.FromArgb(242, 184, 75);
    public static readonly Color Danger = Color.FromArgb(255, 123, 114);

    static readonly float scale = ReadScale();

    static float ReadScale()
    {
        using (Graphics g = Graphics.FromHwnd(IntPtr.Zero)) return g.DpiX / 96f;
    }

    // Px переводит размер из макета в пиксели с учётом масштаба Windows.
    public static int Px(int v) { return (int)Math.Round(v * scale); }

    public static Font Font(float points, FontStyle style) { return new Font("Segoe UI", points, style); }

    public static Label Label(string text, float points, FontStyle style, Color color)
    {
        Label l = new Label();
        l.Text = text;
        l.Font = Font(points, style);
        l.ForeColor = color;
        l.AutoSize = true;
        l.UseMnemonic = false;
        l.Margin = new Padding(0);
        return l;
    }

    public static Button Button(string text, bool primary)
    {
        Button b = new Button();
        b.Text = text;
        b.Font = Font(11, FontStyle.Bold);
        b.FlatStyle = FlatStyle.Flat;
        b.FlatAppearance.BorderSize = 0;
        b.BackColor = primary ? Accent : Line;
        b.ForeColor = primary ? Back : Text;
        b.UseMnemonic = false;
        b.Margin = new Padding(0);
        return b;
    }

    public static ComboBox Combo()
    {
        ComboBox c = new ComboBox();
        c.DropDownStyle = ComboBoxStyle.DropDownList;
        c.FlatStyle = FlatStyle.Flat;
        c.Font = Font(12, FontStyle.Regular);
        c.BackColor = Line;
        c.ForeColor = Text;
        // Без своей отрисовки Windows оставляет список светлым.
        c.DrawMode = DrawMode.OwnerDrawFixed;
        c.ItemHeight = Px(28);
        c.DrawItem += delegate(object o, DrawItemEventArgs e)
        {
            bool chosen = (e.State & DrawItemState.Selected) != 0 && (e.State & DrawItemState.ComboBoxEdit) == 0;
            using (Brush b = new SolidBrush(chosen ? Accent : Line)) e.Graphics.FillRectangle(b, e.Bounds);
            if (e.Index < 0) return;
            TextRenderer.DrawText(e.Graphics, c.Items[e.Index].ToString(), c.Font, e.Bounds, chosen ? Back : Text,
                TextFormatFlags.VerticalCenter | TextFormatFlags.Left | TextFormatFlags.EndEllipsis | TextFormatFlags.NoPrefix);
        };
        return c;
    }

    public static TableLayoutPanel Column()
    {
        TableLayoutPanel p = new TableLayoutPanel();
        p.ColumnCount = 1;
        p.AutoSize = true;
        p.AutoSizeMode = AutoSizeMode.GrowAndShrink;
        p.Margin = new Padding(0);
        p.BackColor = Color.Transparent;
        return p;
    }

    public static string Minutes(int n)
    {
        int d = n % 10, h = n % 100;
        string w = "минут";
        if (h < 11 || h > 14)
        {
            if (d == 1) w = "минута";
            else if (d >= 2 && d <= 4) w = "минуты";
        }
        return n + " " + w;
    }

    // Span: длительность словами, «1 ч 20 мин».
    public static string Span(int seconds)
    {
        if (seconds < 60) return "меньше минуты";
        int h = seconds / 3600, m = seconds % 3600 / 60;
        string text = h > 0 ? h + " ч" : "";
        if (m > 0) text += (text == "" ? "" : " ") + m + " мин";
        return text;
    }

    // Badge: что написать на значке в трее. До 100 минут это минуты, дальше часы.
    public static string Badge(int seconds)
    {
        if (seconds < 0) return "";
        int m = seconds / 60;
        return m < 100 ? m.ToString() : (m / 60) + "ч";
    }

    public static void Umbrella(Graphics g, RectangleF r, Color color)
    {
        g.SmoothingMode = SmoothingMode.AntiAlias;
        float s = r.Width, cx = r.X + s / 2, brim = r.Y + s * 0.55f;
        using (Brush b = new SolidBrush(color))
            g.FillPie(b, r.X + s * 0.03f, r.Y + s * 0.10f, s * 0.94f, s * 0.90f, 180, 180);
        using (Pen p = new Pen(color, Math.Max(1.6f, s * 0.08f)))
        {
            p.StartCap = p.EndCap = LineCap.Round;
            g.DrawLine(p, cx, r.Y + s * 0.06f, cx, r.Y + s * 0.12f);
            g.DrawLine(p, cx, brim, cx, r.Y + s * 0.82f);
            g.DrawArc(p, cx, r.Y + s * 0.72f, s * 0.2f, s * 0.2f, 0, 180);
        }
    }

    // Number рисует плашку с числом: цифры на значке 16 на 16 читаются, только если
    // занимают его целиком.
    static void Number(Graphics g, int size, Color color, string text)
    {
        g.SmoothingMode = SmoothingMode.AntiAlias;
        g.TextRenderingHint = TextRenderingHint.AntiAliasGridFit;
        float r = size * 0.22f, w = size - 1;
        using (GraphicsPath p = new GraphicsPath())
        {
            p.AddArc(0, 0, r * 2, r * 2, 180, 90);
            p.AddArc(w - r * 2, 0, r * 2, r * 2, 270, 90);
            p.AddArc(w - r * 2, w - r * 2, r * 2, r * 2, 0, 90);
            p.AddArc(0, w - r * 2, r * 2, r * 2, 90, 90);
            p.CloseFigure();
            using (Brush b = new SolidBrush(color)) g.FillPath(b, p);
        }
        using (StringFormat f = new StringFormat(StringFormat.GenericTypographic))
        {
            f.Alignment = StringAlignment.Center;
            f.LineAlignment = StringAlignment.Center;
            f.FormatFlags |= StringFormatFlags.NoWrap | StringFormatFlags.NoClip;
            // Шрифт уменьшается, пока число не поместится по ширине.
            for (float px = size * 0.86f; ; px -= 0.5f)
            {
                using (Font font = new Font("Segoe UI", px, FontStyle.Bold, GraphicsUnit.Pixel))
                {
                    if (px > 6 && g.MeasureString(text, font, 1000, f).Width > size - 1.5f) continue;
                    using (Brush b = new SolidBrush(Back)) g.DrawString(text, font, b, new RectangleF(0, -size * 0.03f, size, size), f);
                    return;
                }
            }
        }
    }

    // TrayIcon: зонтик или, если задан text, плашка с числом.
    public static Icon TrayIcon(Color color, int size, string text)
    {
        using (Bitmap b = new Bitmap(size, size))
        {
            using (Graphics g = Graphics.FromImage(b))
            {
                if (string.IsNullOrEmpty(text)) Umbrella(g, new RectangleF(0, 0, size, size), color);
                else Number(g, size, color, text);
            }
            IntPtr h = b.GetHicon();
            try { using (Icon i = Icon.FromHandle(h)) return (Icon)i.Clone(); }
            finally { Native.DestroyIcon(h); }
        }
    }
}

static class Native
{
    public static readonly IntPtr Topmost = new IntPtr(-1);
    public const int ToolWindow = 0x80, NoActivate = 0x08000000;

    [DllImport("user32.dll")] public static extern bool DestroyIcon(IntPtr h);
    [DllImport("user32.dll")] public static extern IntPtr GetForegroundWindow();
    [DllImport("user32.dll")] public static extern bool SetForegroundWindow(IntPtr h);
    [DllImport("user32.dll")] static extern bool SetWindowPos(IntPtr h, IntPtr after, int x, int y, int w, int hh, uint flags);
    [DllImport("user32.dll")] static extern void keybd_event(byte vk, byte scan, uint flags, UIntPtr extra);

    // Рабочие столы Windows (не виртуальные): как тот, на котором живёт запрос
    // прав администратора. Окна одного стола не могут появиться поверх другого.
    const uint SwitchRight = 0x100, ReadRight = 0x1, AllRights = 0x10000000;
    [DllImport("user32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
    static extern IntPtr CreateDesktopW(string name, IntPtr device, IntPtr mode, uint flags, uint access, IntPtr sa);
    [DllImport("user32.dll", CharSet = CharSet.Unicode)] static extern IntPtr OpenDesktopW(string name, uint flags, bool inherit, uint access);
    [DllImport("user32.dll")] static extern IntPtr OpenInputDesktop(uint flags, bool inherit, uint access);
    [DllImport("user32.dll", CharSet = CharSet.Unicode)]
    static extern bool GetUserObjectInformationW(IntPtr h, int index, StringBuilder buf, int size, out int need);
    [DllImport("user32.dll")] public static extern bool SetThreadDesktop(IntPtr h);
    [DllImport("user32.dll")] public static extern bool SwitchDesktop(IntPtr h);
    [DllImport("user32.dll")] public static extern bool CloseDesktop(IntPtr h);

    public static IntPtr NewDesktop(string name) { return CreateDesktopW(name, IntPtr.Zero, IntPtr.Zero, 0, AllRights, IntPtr.Zero); }

    // InputDesktop: имя стола, который сейчас на экране. Пусто, если это защищённый
    // экран самой Windows: вход, Ctrl+Alt+Del, запрос прав администратора.
    public static string InputDesktop()
    {
        IntPtr h = OpenInputDesktop(0, false, ReadRight);
        if (h == IntPtr.Zero) return "";
        StringBuilder b = new StringBuilder(256);
        int need;
        bool ok = GetUserObjectInformationW(h, 2, b, b.Capacity * 2, out need); // UOI_NAME
        CloseDesktop(h);
        return ok ? b.ToString() : "";
    }

    // ShowDefault возвращает на экран обычный рабочий стол.
    public static void ShowDefault()
    {
        IntPtr h = OpenDesktopW("Default", 0, false, SwitchRight);
        if (h == IntPtr.Zero) return;
        SwitchDesktop(h);
        CloseDesktop(h);
    }

    // ShowTrayIcons включает в этой учётной записи показ всех значков у часов. Иначе
    // Windows 10 прячет новый значок за стрелкой, и остатка времени не видно. Отдельно
    // для одного значка такой настройки у Windows 10 нет. Панель задач читает её
    // только при запуске, поэтому значок выйдет из-за стрелки со следующего входа в
    // Windows: сообщения о смене настроек она не слушает, это проверено.
    public static void ShowTrayIcons()
    {
        try
        {
            using (RegistryKey k = Registry.CurrentUser.OpenSubKey(@"Software\Microsoft\Windows\CurrentVersion\Explorer", true))
            {
                if (k == null) return;
                object v = k.GetValue("EnableAutoTray");
                if (v is int && (int)v == 0) return;
                k.SetValue("EnableAutoTray", 0, RegistryValueKind.DWord);
            }
        }
        catch (Exception) { } // не вышло: значок останется за стрелкой, подсказка про неё уже была
    }

    [StructLayout(LayoutKind.Sequential)] struct LastInput { public uint Size, Time; }
    [DllImport("user32.dll")] static extern bool GetLastInputInfo(ref LastInput i);

    public static void Raise(IntPtr h)
    {
        SetWindowPos(h, Topmost, 0, 0, 0, 0, 0x1 | 0x2 | 0x10); // без сдвига, размера и активации
    }

    // Windows не даёт фоновой программе забрать фокус, пока та не «получила ввод».
    // Пустое нажатие снимает этот запрет и ничего не печатает.
    public static void Focus(IntPtr h)
    {
        keybd_event(0, 0, 0, UIntPtr.Zero);
        SetForegroundWindow(h);
    }

    // IdleSeconds: сколько не трогали мышь и клавиатуру.
    public static int IdleSeconds()
    {
        LastInput i = new LastInput();
        i.Size = (uint)Marshal.SizeOf(i);
        if (!GetLastInputInfo(ref i)) return 0;
        return (int)(unchecked((uint)Environment.TickCount - i.Time) / 1000);
    }
}
