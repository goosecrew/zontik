using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.Drawing;
using System.Threading;
using System.Windows.Forms;
using Microsoft.Win32;
using Timer = System.Windows.Forms.Timer;

// LockForm закрывает один монитор. Поле кода есть только на главном.
class LockForm : Form
{
    public readonly CodeBox Code;
    readonly Label title, opens, hint;
    readonly TableLayoutPanel card;
    readonly bool topmost;
    public bool MayClose;

    public LockForm(Rectangle bounds, bool main, bool topmost, Submit submit)
    {
        this.topmost = topmost;
        Text = "Zontik";
        BackColor = Theme.Back;
        FormBorderStyle = FormBorderStyle.None;
        StartPosition = FormStartPosition.Manual;
        ShowInTaskbar = false;
        DoubleBuffered = true;
        Bounds = bounds;
        TopMost = topmost;
        if (!main) return;

        card = Theme.Column();
        card.BackColor = Theme.Card;
        card.Padding = new Padding(Theme.Px(40), Theme.Px(32), Theme.Px(40), Theme.Px(20));
        PictureBox logo = new PictureBox();
        logo.Size = new Size(Theme.Px(56), Theme.Px(56));
        logo.Margin = new Padding(0, 0, 0, Theme.Px(16));
        logo.Paint += delegate(object o, PaintEventArgs e) { Theme.Umbrella(e.Graphics, logo.ClientRectangle, Theme.Accent); };
        card.Controls.Add(logo);

        int width = Theme.Px(376);
        title = Theme.Label("", 20, FontStyle.Bold, Theme.Text);
        title.MaximumSize = new Size(width, 0);
        card.Controls.Add(title);
        opens = Theme.Label("", 12, FontStyle.Regular, Theme.Text);
        opens.MaximumSize = new Size(width, 0);
        opens.Margin = new Padding(0, Theme.Px(10), 0, 0);
        card.Controls.Add(opens);
        hint = Theme.Label("", 10, FontStyle.Regular, Theme.Muted);
        hint.MaximumSize = new Size(width, 0);
        hint.Margin = new Padding(0, Theme.Px(6), 0, Theme.Px(24));
        card.Controls.Add(hint);
        Code = new CodeBox(submit);
        card.Controls.Add(Code);
        KeyPreview = true;
        KeyPress += delegate(object o, KeyPressEventArgs e) { if (Code.Visible) Code.Take(e); };
        Controls.Add(card);
        card.SizeChanged += delegate { Center(); };
        SizeChanged += delegate { Center(); };
    }

    void Center()
    {
        if (card != null) card.Location = new Point((ClientSize.Width - card.Width) / 2, (ClientSize.Height - card.Height) / 2);
    }

    public void ShowState(State s)
    {
        if (card == null) return;
        title.Text = s.Kind == "locked" ? "Компьютер закрыли родители" : s.Kind == "hours" ? "Сейчас компьютер закрыт" : "Время на сегодня вышло";
        opens.Text = s.Opens == "" ? "Откроется, когда они разрешат." : "Откроется " + s.Opens + ".";
        hint.Text = "Открытые программы не закрыты, всё останется на месте." +
            (s.HasCode ? "" : " Продлить время можно в веб-панели.");
        Code.Visible = s.HasCode;
        Center();
    }

    protected override CreateParams CreateParams
    {
        get
        {
            // Служебное окно не попадает в Alt+Tab.
            CreateParams p = base.CreateParams;
            p.ExStyle |= Native.ToolWindow;
            return p;
        }
    }

    protected override bool ShowWithoutActivation { get { return !topmost; } }

    protected override void OnFormClosing(FormClosingEventArgs e)
    {
        if (!MayClose && e.CloseReason == CloseReason.UserClosing) e.Cancel = true;
        base.OnFormClosing(e);
    }
}

// LockScreen закрывает экран. Окна стоят на отдельном рабочем столе Windows, поэтому
// «Пуск», поиск, Win+Tab и остальные программы не могут появиться поверх. Стол
// привязан к потоку, так что у блокировки свой поток. Снаружи всё вызывается из
// главного потока, и submit приходит туда же.
class LockScreen
{
    public const string DesktopPrefix = "zontik-lock-";

    readonly Control ui;
    readonly bool offscreen;
    readonly Submit submit;
    Thread thread;
    // Дальше: всё, чем владеет поток блокировки.
    readonly List<LockForm> forms = new List<LockForm>();
    readonly uint self = (uint)Process.GetCurrentProcess().Id;
    Control inside;
    Timer guard;
    IntPtr desktop;
    string name;
    State state;

    // offscreen: стол создаётся, но на экран не выводится (для тестов).
    public LockScreen(Control ui, bool offscreen, Submit submit)
    {
        this.ui = ui;
        this.offscreen = offscreen;
        this.submit = submit;
        SystemEvents.DisplaySettingsChanged += delegate { Post(delegate { Build(); }); };
    }

    public void Update(State s)
    {
        if (thread != null) { Post(delegate { state = s; foreach (LockForm f in forms) f.ShowState(s); }); return; }
        state = s;
        ManualResetEvent ready = new ManualResetEvent(false);
        thread = new Thread(delegate() { Run(ready); });
        // Не STA: для STA .NET сам создаёт скрытое окно, а поток с окном нельзя
        // перевести на другой стол.
        thread.SetApartmentState(ApartmentState.MTA);
        thread.IsBackground = true;
        thread.Start();
        ready.WaitOne();
    }

    public void Result(bool ok, string text)
    {
        Post(delegate { foreach (LockForm f in forms) if (f.Code != null) f.Code.Result(ok, text); });
    }

    public void Hide()
    {
        if (thread == null) return;
        // Стол возвращает сам поток блокировки, уже остановив сторожа. Если делать это
        // отсюда, сторож успевает принять обычный стол за чужой и закрыть экран снова.
        Post(delegate { guard.Stop(); if (!offscreen) Native.ShowDefault(); Application.ExitThread(); });
        thread.Join(3000);
        thread = null;
        Recover();
        if (desktop != IntPtr.Zero) Native.CloseDesktop(desktop);
        desktop = IntPtr.Zero;
    }

    // Recover открывает экран, если блокировки уже нет, а её стол остался: например,
    // время продлили, пока был открыт экран Ctrl+Alt+Del.
    public void Recover()
    {
        if (thread == null && !offscreen && Native.InputDesktop().StartsWith(DesktopPrefix)) Native.ShowDefault();
    }

    void Post(MethodInvoker f)
    {
        if (thread != null) inside.BeginInvoke(f);
    }

    void Run(ManualResetEvent ready)
    {
        Application.SetUnhandledExceptionMode(UnhandledExceptionMode.ThrowException);
        name = DesktopPrefix + self;
        desktop = Native.NewDesktop(name);
        if (desktop != IntPtr.Zero && !Native.SetThreadDesktop(desktop))
        {
            Native.CloseDesktop(desktop);
            desktop = IntPtr.Zero; // останется обычное окно поверх всех: хуже, но закрывает
        }
        inside = new Control();
        inside.CreateControl();
        IntPtr handle = inside.Handle;
        Build();
        guard = new Timer();
        if (!offscreen)
        {
            guard.Interval = 200;
            guard.Tick += delegate { Guard(); };
            guard.Start();
            Guard();
        }
        ready.Set();
        Application.Run();
        guard.Dispose();
        Clear();
        inside.Dispose();
    }

    void Clear()
    {
        foreach (LockForm f in forms) { f.MayClose = true; f.Close(); f.Dispose(); }
        forms.Clear();
    }

    void Build()
    {
        Clear();
        Submit back = delegate(Ask ask) { ui.BeginInvoke((MethodInvoker)delegate { submit(ask); }); };
        if (offscreen) forms.Add(new LockForm(new Rectangle(-32000, -32000, 1280, 720), true, false, back));
        else foreach (Screen m in Screen.AllScreens) forms.Add(new LockForm(m.Bounds, m.Primary, true, back));
        foreach (LockForm f in forms) { f.ShowState(state); f.Show(); }
    }

    // Guard возвращает блокировку на экран, если другая программа её увела.
    void Guard()
    {
        if (desktop != IntPtr.Zero)
        {
            string now = Native.InputDesktop();
            if (now == "") return; // защищённый экран самой Windows
            if (now != name && !Native.SwitchDesktop(desktop)) return;
        }
        foreach (LockForm f in forms) Native.Raise(f.Handle);
        // Активным должно быть именно окно с полем кода. Проверить, что окно нашего
        // процесса, мало: на отдельном столе Windows заводит в нём свой индикатор
        // раскладки (UAC_InputIndicatorOverlayWnd), и тот забирает клавиатуру себе.
        IntPtr front = Native.GetForegroundWindow();
        if (front == IntPtr.Zero && desktop == IntPtr.Zero) return;
        foreach (LockForm f in forms)
        {
            if (f.Code == null || f.Handle == front) continue;
            Native.Focus(f.Handle);
            f.Activate();
            f.Code.FocusCode();
        }
    }
}
