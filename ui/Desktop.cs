using System;
using System.Collections;
using System.Collections.Generic;
using System.Drawing;
using System.IO;
using System.IO.Pipes;
using System.Security.Principal;
using System.Text;
using System.Threading;
using System.Web.Script.Serialization;
using System.Windows.Forms;
using Timer = System.Windows.Forms.Timer;

class State
{
    public string Kind = "", Opens = "";
    public int Remaining = -1; // секунды, -1: без ограничений
    public bool HasCode;
    public bool Blocked { get { return Kind == "limit" || Kind == "hours" || Kind == "locked"; } }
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
        Size = new Size(Theme.Px(380), Theme.Px(96));
        Rectangle area = Screen.PrimaryScreen.WorkingArea;
        Location = offscreen ? new Point(-32000, -32000) : new Point(area.Right - Width - Theme.Px(16), area.Bottom - (Height + Theme.Px(12)) * (open.Count + 1));
        open.Add(this);
        FormClosed += delegate { open.Remove(this); };

        Label title = Theme.Label(head, head.Length > 20 ? 11 : 14, FontStyle.Bold, Theme.Text);
        title.Location = new Point(Theme.Px(80), Theme.Px(18));
        title.AutoSize = false;
        title.AutoEllipsis = true;
        title.Size = new Size(Width - Theme.Px(92), Theme.Px(30));
        Label text = Theme.Label(body, 10, FontStyle.Regular, Theme.Muted);
        text.Location = new Point(Theme.Px(81), Theme.Px(50));
        Controls.Add(title);
        Controls.Add(text);
        Click += delegate { Close(); };
        title.Click += delegate { Close(); };
        text.Click += delegate { Close(); };

        Timer t = new Timer();
        t.Interval = 12000;
        t.Tick += delegate { t.Stop(); Close(); };
        t.Start();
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
    readonly ToolStripMenuItem status = new ToolStripMenuItem(), extend = new ToolStripMenuItem("Продлить время…");
    readonly LockScreen locker;
    readonly JavaScriptSerializer json = new JavaScriptSerializer();
    readonly StreamWriter writer;
    readonly Timer idle = new Timer(), watch = new Timer();
    CodeForm codeForm;
    AppForm appForm;
    List<AppItem> apps = new List<AppItem>();
    string front = ""; // программа на переднем плане
    Color trayColor = Color.Empty;

    public Desktop(string pipe, bool offscreen)
    {
        this.offscreen = offscreen;
        ui.CreateControl();
        IntPtr handle = ui.Handle; // создаёт окно, через которое сюда вернётся поток чтения

        // Права «создать ещё один канал» у нас нет, поэтому GENERIC_WRITE не подходит.
        NamedPipeClientStream stream = new NamedPipeClientStream(".", pipe,
            PipeAccessRights.ReadData | PipeAccessRights.WriteData | PipeAccessRights.ReadAttributes | PipeAccessRights.WriteAttributes | PipeAccessRights.Synchronize,
            PipeOptions.Asynchronous, TokenImpersonationLevel.Identification, HandleInheritability.None);
        stream.Connect(20000);
        writer = new StreamWriter(stream, new UTF8Encoding(false));
        writer.NewLine = "\n";
        writer.AutoFlush = true;

        locker = new LockScreen(ui, offscreen, Submit);
        ContextMenuStrip menu = new ContextMenuStrip();
        status.Enabled = false;
        extend.Click += delegate { OpenCodeForm(); };
        menu.Items.Add(status);
        menu.Items.Add(extend);
        tray.ContextMenuStrip = menu;
        tray.DoubleClick += delegate { if (extend.Enabled) OpenCodeForm(); };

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
                s.HasCode = Flag(m, "has_code");
                Show(s);
                ShowApps(m);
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
            locker.Update(s);
        }
        else locker.Hide();

        Color c = s.Blocked || (s.Remaining >= 0 && s.Remaining < 600) ? Theme.Danger : Theme.Accent;
        if (c != trayColor)
        {
            Icon old = tray.Icon;
            tray.Icon = Theme.TrayIcon(c, SystemInformation.SmallIconSize.Width);
            if (old != null) old.Dispose();
            trayColor = c;
        }
        string text = Describe(s);
        if (tray.Text != text) tray.Text = text;
        if (status.Text != text) status.Text = text;
        extend.Enabled = s.HasCode;
        tray.Visible = true;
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

    static string Describe(State s)
    {
        if (s.Blocked) return s.Kind == "limit" ? "Время вышло" : "Компьютер закрыт";
        if (s.Remaining < 0) return "Время не ограничено";
        if (s.Remaining < 60) return "Осталось меньше минуты";
        int h = s.Remaining / 3600, m = s.Remaining % 3600 / 60;
        string text = "Осталось";
        if (h > 0) text += " " + h + " ч";
        if (m > 0) text += " " + m + " мин";
        return text;
    }

    void OpenCodeForm()
    {
        if (codeForm == null)
        {
            codeForm = new CodeForm(Submit, apps, offscreen);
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
