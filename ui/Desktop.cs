using System;
using System.Collections;
using System.Collections.Generic;
using System.Diagnostics;
using System.Drawing;
using System.IO;
using System.IO.Pipes;
using System.Security.Principal;
using System.Text;
using System.Threading;
using System.Web.Script.Serialization;
using System.Windows.Forms;
using Timer = System.Windows.Forms.Timer;

// UserItem: учётная запись под контролем, как её видит родитель.
class UserItem
{
    public string Sid = "", Name = "", Kind = "";
    public int Remaining = -1;
    public bool Present;
    public override string ToString() { return Name; }
}

class State
{
    public string Kind = "", Opens = "";
    public int Remaining = -1; // секунды, -1: без ограничений
    public int Used, Limit;    // потрачено за сегодня и дневной лимит, секунды
    public bool HasCode;
    // Parent: эта учётная запись не под контролем. Ей показываем остальных.
    public bool Parent;
    public List<UserItem> Users = new List<UserItem>();
    public string Link = "", Panel = "", Version = "";
    public bool Blocked { get { return !Parent && (Kind == "limit" || Kind == "hours" || Kind == "locked"); } }

    // Describe: одна строка о том, сколько осталось.
    public static string Describe(string kind, int remaining)
    {
        if (kind == "limit") return "Время вышло";
        if (kind == "hours" || kind == "locked") return "Компьютер закрыт";
        if (remaining < 0) return "Время не ограничено";
        return "Осталось " + Theme.Span(remaining);
    }
}

// Toast: предупреждение в углу. Без звука и не забирает фокус у игры или текста.
class Toast : Form
{
    static readonly List<Toast> open = new List<Toast>();

    public Toast(string head, string body, bool offscreen)
    {
        BackColor = Theme.Card;
        FormBorderStyle = FormBorderStyle.None;
        StartPosition = FormStartPosition.Manual;
        ShowInTaskbar = false;
        TopMost = !offscreen;
        bool tall = body.Length > 42;
        Size = new Size(Theme.Px(380), Theme.Px(tall ? 118 : 96));
        Rectangle area = Screen.PrimaryScreen.WorkingArea;
        int above = 0;
        foreach (Toast t in open) above += t.Height + Theme.Px(12);
        Location = offscreen ? new Point(-32000, -32000) : new Point(area.Right - Width - Theme.Px(16), area.Bottom - Height - Theme.Px(12) - above);
        open.Add(this);
        FormClosed += delegate { open.Remove(this); };

        Label title = Theme.Label(head, head.Length > 20 ? 11 : 14, FontStyle.Bold, Theme.Text);
        title.Location = new Point(Theme.Px(80), Theme.Px(18));
        title.AutoSize = false;
        title.AutoEllipsis = true;
        title.Size = new Size(Width - Theme.Px(92), Theme.Px(30));
        Label text = Theme.Label(body, 10, FontStyle.Regular, Theme.Muted);
        text.Location = new Point(Theme.Px(81), Theme.Px(50));
        text.MaximumSize = new Size(Width - Theme.Px(96), 0);
        Controls.Add(title);
        Controls.Add(text);
        Click += delegate { Close(); };
        title.Click += delegate { Close(); };
        text.Click += delegate { Close(); };

        Timer timer = new Timer();
        timer.Interval = tall ? 20000 : 12000;
        timer.Tick += delegate { timer.Stop(); Close(); };
        timer.Start();
    }

    protected override void OnPaint(PaintEventArgs e)
    {
        base.OnPaint(e);
        using (Pen p = new Pen(Theme.Line)) e.Graphics.DrawRectangle(p, 0, 0, Width - 1, Height - 1);
        Theme.Umbrella(e.Graphics, new RectangleF(Theme.Px(20), Theme.Px(26), Theme.Px(44), Theme.Px(44)), Theme.Accent);
    }

    protected override bool ShowWithoutActivation { get { return true; } }

    protected override CreateParams CreateParams
    {
        get
        {
            CreateParams p = base.CreateParams;
            p.ExStyle |= Native.ToolWindow | Native.NoActivate;
            return p;
        }
    }
}

// Desktop связывает агента с окнами: одна строка JSON на сообщение.
class Desktop : ApplicationContext
{
    readonly bool offscreen;
    readonly Control ui = new Control();
    readonly NotifyIcon tray = new NotifyIcon();
    readonly ToolStripMenuItem status = new ToolStripMenuItem(), extend = new ToolStripMenuItem("Продлить время…"),
        panel = new ToolStripMenuItem("Открыть панель");
    readonly LockScreen locker;
    readonly JavaScriptSerializer json = new JavaScriptSerializer();
    readonly StreamWriter writer;
    readonly Timer idle = new Timer(), watch = new Timer();
    CodeForm codeForm;
    AppForm appForm;
    InfoForm info;
    DateTime infoClosed;
    List<AppItem> apps = new List<AppItem>();
    State state = new State();
    string front = ""; // программа на переднем плане
    string trayLook = "";

    public Desktop(string pipe, bool offscreen)
    {
        this.offscreen = offscreen;
        ui.CreateControl();
        IntPtr handle = ui.Handle; // создаёт окно, через которое сюда вернётся поток чтения

        // Права «создать ещё один канал» у нас нет, поэтому GENERIC_WRITE не подходит.
        NamedPipeClientStream stream = new NamedPipeClientStream(".", pipe,
            PipeAccessRights.ReadData | PipeAccessRights.WriteData | PipeAccessRights.ReadAttributes | PipeAccessRights.WriteAttributes | PipeAccessRights.Synchronize,
            PipeOptions.Asynchronous, TokenImpersonationLevel.Identification, HandleInheritability.None);
        stream.Connect(10000); // агента уже нет: незачем долго держать файл занятым
        writer = new StreamWriter(stream, new UTF8Encoding(false));
        writer.NewLine = "\n";
        writer.AutoFlush = true;

        locker = new LockScreen(ui, offscreen, Submit);
        ContextMenuStrip menu = new ContextMenuStrip();
        status.Enabled = false;
        extend.Click += delegate { OpenCodeForm(); };
        panel.Click += delegate { OpenPanel(); };
        menu.Items.Add(status);
        menu.Items.Add(extend);
        menu.Items.Add(panel);
        tray.ContextMenuStrip = menu;
        tray.MouseClick += delegate(object o, MouseEventArgs e) { if (e.Button == MouseButtons.Left) ToggleInfo(); };

        idle.Interval = 2000;
        idle.Tick += delegate { SendIdle(); locker.Recover(); };
        idle.Start();
        SendIdle();
        watch.Interval = 300;
        watch.Tick += delegate { if (Apps.Foreground() != front) SendIdle(); };
        watch.Start();

        Thread t = new Thread(delegate() { Read(new StreamReader(stream, Encoding.UTF8)); });
        t.IsBackground = true;
        t.Start();
    }

    void Read(StreamReader r)
    {
        try
        {
            string line;
            while ((line = r.ReadLine()) != null)
            {
                Dictionary<string, object> m = json.Deserialize<Dictionary<string, object>>(line);
                ui.BeginInvoke((MethodInvoker)delegate { Handle(m); });
            }
        }
        catch (IOException) { }
        // Агент завершился или просит уйти.
        ui.BeginInvoke((MethodInvoker)Quit);
    }

    void Quit()
    {
        tray.Visible = false;
        locker.Hide();
        Environment.Exit(0);
    }

    static string Str(Dictionary<string, object> m, string key)
    {
        object v;
        return m.TryGetValue(key, out v) && v != null ? v.ToString() : "";
    }

    static int Num(Dictionary<string, object> m, string key)
    {
        object v;
        return m.TryGetValue(key, out v) && v != null ? Convert.ToInt32(v) : 0;
    }

    static bool Flag(Dictionary<string, object> m, string key) { return Str(m, key) == "True"; }

    void Handle(Dictionary<string, object> m)
    {
        switch (Str(m, "type"))
        {
            case "state":
                State s = new State();
                s.Kind = Str(m, "state");
                s.Opens = Str(m, "opens");
                s.Remaining = Num(m, "remaining");
                s.Used = Num(m, "used");
                s.Limit = Num(m, "limit");
                s.HasCode = Flag(m, "has_code");
                s.Parent = Flag(m, "parent");
                s.Link = Str(m, "link");
                s.Panel = Str(m, "panel");
                s.Version = Str(m, "version");
                foreach (Dictionary<string, object> u in Items(m, "users"))
                {
                    UserItem i = new UserItem();
                    i.Sid = Str(u, "sid");
                    i.Name = Str(u, "name");
                    i.Kind = Str(u, "state");
                    i.Remaining = Num(u, "remaining");
                    i.Present = Flag(u, "present");
                    s.Users.Add(i);
                }
                state = s;
                ShowApps(m);
                Show(s);
                break;
            case "hello":
                if (Flag(m, "parent")) new Toast("Zontik работает", "Значок зонтика в трее показывает время ребёнка и открывает панель. Если его не видно, он за стрелкой «^».", offscreen).Show();
                else new Toast("Zontik считает время", "Сколько осталось, видно на значке в трее, справа внизу. Если его не видно, он за стрелкой «^».", offscreen).Show();
                break;
            case "show_tray":
                if (!offscreen) Native.ShowTrayIcons();
                break;
            case "warn":
                new Toast("Осталось " + Theme.Minutes(Num(m, "minutes")), "Самое время сохраниться", offscreen).Show();
                break;
            case "app_warn":
                string left = Theme.Minutes(Num(m, "minutes"));
                new Toast(Str(m, "name"), Str(m, "state") == "grace" ? "Лимит исчерпан, " + left + " на завершение" : "Осталось " + left, offscreen).Show();
                break;
            case "block":
                Block(m);
                break;
            case "result":
                bool ok = Flag(m, "ok");
                locker.Result(ok, Str(m, "error"));
                if (codeForm != null)
                {
                    codeForm.Code.Result(ok, Str(m, "error"));
                    if (ok) codeForm.Close();
                }
                if (appForm != null)
                {
                    if (appForm.Code != null) appForm.Code.Result(ok, Str(m, "error"));
                    if (ok) appForm.Close();
                }
                if (ok && Str(m, "note") != "") new Toast("Время добавлено", Str(m, "note"), offscreen).Show();
                break;
        }
    }

    void Show(State s)
    {
        // Сначала экран, потом трей: значок рисует Проводник, и если он завис, мы бы
        // ждали его при закрытом экране.
        if (s.Blocked)
        {
            if (codeForm != null) codeForm.Close();
            if (appForm != null) appForm.Close();
            if (info != null) info.Hide();
            locker.Update(s);
        }
        else locker.Hide();

        bool low = s.Blocked || (!s.Parent && s.Remaining >= 0 && s.Remaining < 600);
        Color c = low ? Theme.Danger : s.Parent && s.Link != "" ? Theme.Muted : Theme.Accent;
        // На значке цифры: минуты или часы. Так остаток виден без наведения мыши.
        string badge = s.Parent || s.Blocked ? "" : Theme.Badge(s.Remaining);
        string look = c.ToArgb() + "/" + badge;
        if (look != trayLook)
        {
            Icon old = tray.Icon;
            tray.Icon = Theme.TrayIcon(c, SystemInformation.SmallIconSize.Width, badge);
            if (old != null) old.Dispose();
            trayLook = look;
        }
        string text = Tip(s);
        if (tray.Text != text) tray.Text = text;
        if (status.Text != text) status.Text = text;
        extend.Enabled = s.HasCode && (!s.Parent || s.Users.Count > 0);
        panel.Visible = s.Parent && Web(s.Panel);
        tray.Visible = true;
        if (info != null && info.Visible) info.Fill(s, apps);
    }

    // Tip: подсказка у значка. Windows принимает не больше 63 символов.
    static string Tip(State s)
    {
        string text = State.Describe(s.Kind, s.Remaining);
        if (s.Parent)
        {
            text = "Zontik";
            if (s.Link != "") text += ": нет связи с панелью";
            else if (s.Users.Count > 0) text += ": " + s.Users[0].Name + ", " + UserText(s.Users[0]);
        }
        return text.Length > 63 ? text.Substring(0, 62) + "…" : text;
    }

    public static string UserText(UserItem u)
    {
        if (u.Kind == "") return "ждём данных";
        string text = State.Describe(u.Kind, u.Remaining);
        if (u.Kind == "locked") text = "Закрыт из панели";
        if (u.Kind == "hours") text = "Запрещённые часы";
        if (u.Kind == "extended") text += ", продление";
        return char.ToLower(text[0]) + text.Substring(1);
    }

    static bool Web(string url)
    {
        return url.StartsWith("http://", StringComparison.OrdinalIgnoreCase) || url.StartsWith("https://", StringComparison.OrdinalIgnoreCase);
    }

    static ArrayList Items(Dictionary<string, object> m, string key)
    {
        object v;
        return m.TryGetValue(key, out v) && v != null ? (ArrayList)v : new ArrayList();
    }

    void ShowApps(Dictionary<string, object> m)
    {
        List<AppItem> next = new List<AppItem>();
        foreach (Dictionary<string, object> a in Items(m, "apps"))
        {
            AppItem i = new AppItem();
            i.Path = Str(a, "path");
            i.Name = Str(a, "name");
            i.Kind = Str(a, "state");
            i.Limit = Flag(a, "limit");
            i.Remaining = Num(a, "remaining");
            next.Add(i);
        }
        apps = next;
        List<string> hide = new List<string>();
        foreach (object p in Items(m, "hide")) hide.Add((string)p);
        Apps.Hide(hide);
        // Время добавили из панели: окно про него больше не нужно.
        if (appForm != null && !hide.Exists(delegate(string p) { return Same(p, appForm.App); })) appForm.Close();
    }

    static bool Same(string a, string b) { return string.Equals(a, b, StringComparison.OrdinalIgnoreCase); }

    // Block: на переднем плане программа, время которой вышло.
    void Block(Dictionary<string, object> m)
    {
        string path = Str(m, "app");
        Apps.Hide(new string[] { path });
        if (appForm != null && !Same(appForm.App, path)) appForm.Close();
        if (appForm == null)
        {
            AppItem a = apps.Find(delegate(AppItem i) { return Same(i.Path, path); }) ?? new AppItem();
            a.Path = path;
            a.Name = Str(m, "name");
            a.Kind = Str(m, "state");
            appForm = new AppForm(a, Str(m, "opens"), Flag(m, "has_code"), offscreen, Submit);
            appForm.FormClosed += delegate { appForm = null; };
            appForm.Show();
        }
        if (offscreen) return;
        Native.Focus(appForm.Handle);
        appForm.Activate();
        if (appForm.Code != null) appForm.Code.FocusCode();
    }

    // ToggleInfo: щелчок по значку открывает и закрывает окно с остатком.
    void ToggleInfo()
    {
        if (state.Blocked) return;
        if (info != null && info.Visible) { info.Hide(); return; }
        // Щелчок по значку сначала отнимает у окна фокус, и оно прячется само.
        if ((DateTime.UtcNow - infoClosed).TotalMilliseconds < 400) return;
        if (info == null)
        {
            info = new InfoForm(offscreen, delegate { info.Hide(); OpenCodeForm(); }, delegate { info.Hide(); OpenPanel(); });
            info.VisibleChanged += delegate { if (!info.Visible) infoClosed = DateTime.UtcNow; };
        }
        info.Fill(state, apps);
        info.Show();
        if (offscreen) return;
        Native.Focus(info.Handle);
        info.Activate();
    }

    void OpenPanel()
    {
        if (!Web(state.Panel)) return;
        try { Process.Start(state.Panel); }
        catch (Exception) { } // нет браузера по умолчанию: не повод падать
    }

    void OpenCodeForm()
    {
        if (codeForm == null)
        {
            codeForm = new CodeForm(Submit, apps, state.Parent ? state.Users : null, offscreen);
            codeForm.FormClosed += delegate { codeForm = null; };
            codeForm.Show();
        }
        codeForm.Activate();
        codeForm.Code.FocusCode();
    }

    void Submit(Ask ask)
    {
        Dictionary<string, object> m = new Dictionary<string, object>();
        m["type"] = "code";
        m["code"] = ask.Code;
        m["app"] = ask.App;
        m["sid"] = ask.Sid;
        m["minutes"] = ask.Minutes;
        m["until"] = ask.Until;
        m["limit"] = ask.Limit;
        Send(m);
    }

    // SendIdle сообщает о простое и о программе на переднем плане.
    void SendIdle()
    {
        front = Apps.Foreground();
        Dictionary<string, object> m = new Dictionary<string, object>();
        m["type"] = "idle";
        m["seconds"] = Native.IdleSeconds();
        m["app"] = front;
        m["name"] = Apps.NameOf(front);
        Send(m);
    }

    void Send(Dictionary<string, object> m)
    {
        try { writer.WriteLine(json.Serialize(m)); }
        catch (IOException) { Quit(); }
    }
}

// InfoForm: окно по щелчку на значке: сколько осталось и кнопки.
class InfoForm : Form
{
    readonly bool offscreen;
    readonly Label head, sub, foot;
    readonly TableLayoutPanel rows = new TableLayoutPanel();
    readonly Button extend, panel;
    readonly int width = Theme.Px(320);
    string shown = "";

    public InfoForm(bool offscreen, MethodInvoker onExtend, MethodInvoker onPanel)
    {
        this.offscreen = offscreen;
        Text = "Zontik";
        BackColor = Theme.Card;
        FormBorderStyle = FormBorderStyle.None;
        StartPosition = FormStartPosition.Manual;
        ShowInTaskbar = false;
        TopMost = !offscreen;
        AutoSize = true;
        AutoSizeMode = AutoSizeMode.GrowAndShrink;
        KeyPreview = true;
        KeyDown += delegate(object o, KeyEventArgs e) { if (e.KeyCode == Keys.Escape) Hide(); };
        Deactivate += delegate { Hide(); };

        TableLayoutPanel col = Theme.Column();
        col.Padding = new Padding(Theme.Px(20), Theme.Px(16), Theme.Px(20), Theme.Px(16));
        head = Theme.Label("", 15, FontStyle.Bold, Theme.Text);
        head.MaximumSize = new Size(width, 0);
        col.Controls.Add(head);
        sub = Theme.Label("", 10, FontStyle.Regular, Theme.Muted);
        sub.MaximumSize = new Size(width, 0);
        sub.Margin = new Padding(0, Theme.Px(4), 0, 0);
        col.Controls.Add(sub);

        rows.ColumnCount = 2;
        rows.AutoSize = true;
        rows.AutoSizeMode = AutoSizeMode.GrowAndShrink;
        rows.MinimumSize = new Size(width, 0);
        rows.MaximumSize = new Size(width, 0);
        rows.Margin = new Padding(0, Theme.Px(10), 0, 0);
        rows.ColumnStyles.Add(new ColumnStyle(SizeType.Percent, 100));
        rows.ColumnStyles.Add(new ColumnStyle(SizeType.AutoSize));
        col.Controls.Add(rows);

        extend = Theme.Button("Продлить время…", true);
        extend.Size = new Size(width, Theme.Px(40));
        extend.Margin = new Padding(0, Theme.Px(14), 0, 0);
        extend.Click += delegate { onExtend(); };
        col.Controls.Add(extend);
        panel = Theme.Button("Открыть панель", false);
        panel.Size = new Size(width, Theme.Px(40));
        panel.Margin = new Padding(0, Theme.Px(8), 0, 0);
        panel.Click += delegate { onPanel(); };
        col.Controls.Add(panel);

        foot = Theme.Label("", 9, FontStyle.Regular, Theme.Muted);
        foot.MaximumSize = new Size(width, 0);
        foot.Margin = new Padding(0, Theme.Px(10), 0, 0);
        col.Controls.Add(foot);
        Controls.Add(col);
        SizeChanged += delegate { Place(); };
    }

    void Place()
    {
        Rectangle area = Screen.PrimaryScreen.WorkingArea;
        Location = offscreen ? new Point(-32000, -32000) : new Point(area.Right - Width - Theme.Px(12), area.Bottom - Height - Theme.Px(12));
    }

    static string AppText(AppItem a)
    {
        string left = a.Remaining >= 0 ? Theme.Span(a.Remaining) : "";
        switch (a.Kind)
        {
            case "banned": return "запрещена";
            case "limit": return "лимит вышел";
            case "hours": return "сейчас закрыта";
            case "grace": return "лимит вышел, ещё " + left;
            case "extended": return left == "" ? "продлена" : "продлена, ещё " + left;
        }
        return left == "" ? "без лимита" : "осталось " + left;
    }

    // Fill показывает состояние. Строки пересобираются, только когда изменились.
    public void Fill(State s, List<AppItem> apps)
    {
        List<string[]> lines = new List<string[]>(); // название, значение, «плохо»
        if (s.Parent)
        {
            head.Text = "Zontik";
            head.ForeColor = Theme.Text;
            sub.Text = s.Users.Count == 0 ? "Контроль пока ни для кого не включён. Включите его в панели." : "Время на этом компьютере:";
            foreach (UserItem u in s.Users)
            {
                bool bad = u.Kind == "limit" || u.Kind == "hours" || u.Kind == "locked";
                lines.Add(new string[] { u.Name + (u.Present ? " · за компьютером" : ""), Desktop.UserText(u), bad ? "1" : "" });
            }
            lines.Add(new string[] { "Связь с панелью", s.Link == "" ? "есть" : "нет", s.Link == "" ? "" : "1" });
            foot.Text = (s.Link == "" ? "" : "Связь: " + s.Link + ". ") + (s.Version == "" ? "" : "Версия " + s.Version);
            extend.Visible = s.HasCode && s.Users.Count > 0;
            panel.Visible = s.Panel.StartsWith("http", StringComparison.OrdinalIgnoreCase);
        }
        else
        {
            head.Text = State.Describe(s.Kind, s.Remaining);
            head.ForeColor = s.Remaining >= 0 && s.Remaining < 600 ? Theme.Danger : Theme.Text;
            // Потраченное включает и время по продлению, поэтому «из лимита» тут неверно.
            sub.Text = "Сегодня за компьютером " + Theme.Span(s.Used) + "." + (s.Limit > 0 ? " Лимит на день " + Theme.Span(s.Limit) + "." : "") +
                (s.Kind == "extended" ? " Действует продление." : "");
            foreach (AppItem a in apps)
                lines.Add(new string[] { a.Name, AppText(a), a.Kind == "banned" || a.Kind == "limit" || a.Kind == "hours" ? "1" : "" });
            foot.Text = s.HasCode ? "" : "Продлить время могут родители в веб-панели.";
            extend.Visible = s.HasCode;
            panel.Visible = false;
        }
        foot.Visible = foot.Text != "";

        StringBuilder key = new StringBuilder();
        foreach (string[] l in lines) key.Append(l[0]).Append('\n').Append(l[1]).Append('\n').Append(l[2]).Append('\n');
        if (key.ToString() == shown) return;
        shown = key.ToString();
        rows.SuspendLayout();
        rows.Controls.Clear();
        rows.RowCount = 0;
        int n = 0;
        foreach (string[] l in lines)
        {
            Label name = Theme.Label(l[0], 10, FontStyle.Regular, Theme.Text);
            name.AutoSize = false;
            name.AutoEllipsis = true;
            name.Dock = DockStyle.Fill;
            name.Height = Theme.Px(24);
            name.TextAlign = ContentAlignment.MiddleLeft;
            Label value = Theme.Label(l[1], 10, FontStyle.Regular, l[2] == "" ? Theme.Muted : Theme.Danger);
            value.Anchor = AnchorStyles.Right;
            value.Margin = new Padding(Theme.Px(10), 0, 0, 0);
            rows.Controls.Add(name, 0, n);
            rows.Controls.Add(value, 1, n);
            n++;
        }
        rows.Visible = n > 0;
        rows.ResumeLayout();
    }

    protected override void OnPaint(PaintEventArgs e)
    {
        base.OnPaint(e);
        using (Pen p = new Pen(Theme.Line)) e.Graphics.DrawRectangle(p, 0, 0, Width - 1, Height - 1);
    }

    protected override bool ShowWithoutActivation { get { return offscreen; } }

    protected override CreateParams CreateParams
    {
        get
        {
            CreateParams p = base.CreateParams;
            p.ExStyle |= Native.ToolWindow;
            return p;
        }
    }
}
