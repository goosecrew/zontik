using System;
using System.Collections.Generic;
using System.Drawing;
using System.Globalization;
using System.Windows.Forms;

// Ask: просьба продлить время. Решает агент.
class Ask
{
    public string Code = "", App = "", Until = ""; // App пуст: продлить весь компьютер
    public string Sid = ""; // кому продлить, если просит родитель из своей учётной записи
    public int Minutes;
    public bool Limit;
}

delegate void Submit(Ask ask);

// CodeBox: поле родительского кода и выбор времени. Программе время можно дать
// подряд, до указанного часа или прибавить к дневному лимиту.
class CodeBox : TableLayoutPanel
{
    const int Step = 5, Min = 5, Max = 720, UntilStep = 15;
    const int InRow = 0, ToHour = 1, ToLimit = 2;

    readonly TextBox code = new TextBox();
    readonly Label amount, error;
    readonly ComboBox kind = Theme.Combo();
    readonly Button send;
    readonly Timer answer = new Timer();
    readonly Submit submit;
    int minutes = 30;
    DateTime until;
    string app = "";
    // Target: кому продлить, когда окно открыто в учётной записи родителя.
    public string Target = "";

    public CodeBox(Submit submit)
    {
        this.submit = submit;
        ColumnCount = 1;
        AutoSize = true;
        AutoSizeMode = AutoSizeMode.GrowAndShrink;
        Margin = new Padding(0);
        BackColor = Color.Transparent;
        int width = Theme.Px(376);

        Controls.Add(Theme.Label("Код родителя или одноразовый", 10, FontStyle.Regular, Theme.Muted));
        code.Font = Theme.Font(16, FontStyle.Regular);
        code.BackColor = Theme.Back;
        code.ForeColor = Theme.Text;
        code.BorderStyle = BorderStyle.FixedSingle;
        code.UseSystemPasswordChar = true;
        code.MaxLength = 64;
        code.Width = width;
        code.Margin = new Padding(0, Theme.Px(6), 0, Theme.Px(6));
        code.AccessibleName = "Код родителя или одноразовый";
        code.KeyDown += delegate(object o, KeyEventArgs e)
        {
            if (e.KeyCode != Keys.Enter) return;
            e.SuppressKeyPress = true;
            Send();
        };
        Controls.Add(code);
        Label once = Theme.Label("У одноразового кода время своё, выбирать его не нужно.", 9, FontStyle.Regular, Theme.Muted);
        once.MaximumSize = new Size(width, 0);
        once.Margin = new Padding(0, 0, 0, Theme.Px(12));
        Controls.Add(once);

        kind.Width = width;
        kind.Margin = new Padding(0, 0, 0, Theme.Px(14));
        kind.AccessibleName = "Как продлить";
        kind.Visible = false;
        kind.SelectedIndexChanged += delegate { Change(0); };
        Controls.Add(kind);

        TableLayoutPanel row = new TableLayoutPanel();
        row.ColumnCount = 3;
        row.Size = new Size(width, Theme.Px(44));
        row.Margin = new Padding(0, 0, 0, Theme.Px(12));
        row.ColumnStyles.Add(new ColumnStyle(SizeType.Absolute, Theme.Px(52)));
        row.ColumnStyles.Add(new ColumnStyle(SizeType.Percent, 100));
        row.ColumnStyles.Add(new ColumnStyle(SizeType.Absolute, Theme.Px(52)));
        amount = Theme.Label("", 12, FontStyle.Bold, Theme.Text);
        amount.AutoSize = false;
        amount.Dock = DockStyle.Fill;
        amount.TextAlign = ContentAlignment.MiddleCenter;
        row.Controls.Add(StepButton("−", "Меньше", -Step), 0, 0);
        row.Controls.Add(amount, 1, 0);
        row.Controls.Add(StepButton("+", "Больше", Step), 2, 0);
        Controls.Add(row);

        send = Theme.Button("Продлить", true);
        send.Size = new Size(width, Theme.Px(46));
        send.Click += delegate { Send(); };
        Controls.Add(send);

        error = Theme.Label(" ", 10, FontStyle.Regular, Theme.Danger);
        error.MaximumSize = new Size(width, 0);
        error.MinimumSize = new Size(width, Theme.Px(40));
        error.Margin = new Padding(0, Theme.Px(10), 0, 0);
        Controls.Add(error);

        answer.Interval = 15000;
        answer.Tick += delegate { Result(false, "Служба не ответила, попробуйте ещё раз."); };
        Choose(null);
    }

    // Choose выбирает, что продлевать. null: весь компьютер.
    public void Choose(AppItem a)
    {
        app = a == null ? "" : a.Path;
        DateTime t = DateTime.Now.AddMinutes(60);
        until = t.Date.AddMinutes(Math.Ceiling(t.TimeOfDay.TotalMinutes / 30) * 30);
        kind.Items.Clear();
        kind.Items.Add("Подряд, начиная с этой минуты");
        if (a != null) kind.Items.Add("До указанного часа");
        if (a != null && a.Limit) kind.Items.Add("Прибавить к лимиту на сегодня");
        kind.SelectedIndex = InRow;
        kind.Visible = a != null;
        Change(0);
    }

    Button StepButton(string text, string name, int step)
    {
        Button b = Theme.Button(text, false);
        b.Dock = DockStyle.Fill;
        b.Font = Theme.Font(14, FontStyle.Bold);
        b.AccessibleName = name;
        b.Click += delegate { Change(step); };
        return b;
    }

    void Change(int by)
    {
        if (kind.SelectedIndex == ToHour)
        {
            until = until.AddMinutes(Math.Sign(by) * UntilStep);
            amount.Text = "до " + until.ToString("HH:mm", CultureInfo.InvariantCulture);
            return;
        }
        minutes = Math.Max(Min, Math.Min(Max, minutes + by));
        amount.Text = Theme.Minutes(minutes);
    }

    void Send()
    {
        if (!send.Enabled || code.Text.Length == 0) return;
        send.Enabled = false;
        error.Text = " ";
        answer.Start();
        Ask a = new Ask();
        a.Code = code.Text;
        a.App = app;
        a.Sid = Target;
        if (kind.SelectedIndex == ToHour) a.Until = until.ToString("HH:mm", CultureInfo.InvariantCulture);
        else a.Minutes = minutes;
        a.Limit = kind.SelectedIndex == ToLimit;
        submit(a);
    }

    public void Result(bool ok, string text)
    {
        answer.Stop();
        send.Enabled = true;
        code.Clear();
        error.Text = ok || string.IsNullOrEmpty(text) ? " " : text;
        if (ContainsFocus) code.Focus();
    }

    public void Reset()
    {
        Result(true, null);
        minutes = 30;
        Change(0);
    }

    public void FocusCode() { code.Focus(); }

    // Take отправляет в поле кода символ, набранный, пока фокус стоял на кнопке.
    public void Take(KeyPressEventArgs e)
    {
        if (code.Focused || char.IsControl(e.KeyChar) || e.KeyChar == ' ') return;
        code.Focus();
        if (code.TextLength < code.MaxLength) code.AppendText(e.KeyChar.ToString());
        e.Handled = true;
    }
}

// CodeForm: продление заранее, из меню в трее.
class CodeForm : Form
{
    public readonly CodeBox Code;

    // users задан, когда окно открыто у родителя: он выбирает, кому продлить.
    public CodeForm(Submit submit, List<AppItem> apps, List<UserItem> users, bool offscreen)
    {
        Text = "Zontik: продлить время";
        BackColor = Theme.Card;
        FormBorderStyle = FormBorderStyle.FixedDialog;
        MaximizeBox = MinimizeBox = false;
        AutoSize = true;
        AutoSizeMode = AutoSizeMode.GrowAndShrink;
        Padding = new Padding(Theme.Px(24));
        Icon = Theme.TrayIcon(Theme.Accent, 32, "");
        StartPosition = offscreen ? FormStartPosition.Manual : FormStartPosition.CenterScreen;
        if (offscreen) Location = new Point(-32000, -32000);
        TableLayoutPanel col = Theme.Column();
        col.Location = new Point(Theme.Px(24), Theme.Px(20));
        Code = new CodeBox(submit);
        if (users != null)
        {
            ComboBox who = Theme.Combo();
            who.Width = Theme.Px(376);
            who.Margin = new Padding(0, Theme.Px(6), 0, Theme.Px(14));
            who.AccessibleName = "Кому продлить";
            foreach (UserItem u in users) who.Items.Add(u);
            who.SelectedIndexChanged += delegate { Code.Target = ((UserItem)who.SelectedItem).Sid; };
            if (users.Count > 0) who.SelectedIndex = 0;
            col.Controls.Add(Theme.Label("Кому продлить", 10, FontStyle.Regular, Theme.Muted));
            col.Controls.Add(who);
        }
        else if (apps.Count > 0)
        {
            ComboBox what = Theme.Combo();
            what.Width = Theme.Px(376);
            what.Margin = new Padding(0, Theme.Px(6), 0, Theme.Px(14));
            what.AccessibleName = "Что продлить";
            what.Items.Add("Весь компьютер");
            foreach (AppItem a in apps) what.Items.Add(a);
            what.SelectedIndex = 0;
            what.SelectedIndexChanged += delegate { Code.Choose(what.SelectedItem as AppItem); };
            col.Controls.Add(Theme.Label("Что продлить", 10, FontStyle.Regular, Theme.Muted));
            col.Controls.Add(what);
        }
        col.Controls.Add(Code);
        Controls.Add(col);
    }
}
