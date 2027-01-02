// zontik-ui: всё, что ребёнок видит на экране. Программа ничего не решает: время
// считает и код проверяет агент, а сюда приходит готовое состояние.
//
// Собирается компилятором из .NET Framework, который есть в каждой Windows 10,
// поэтому язык ограничен C# 5.
using System;
using System.Collections.Generic;
using System.Drawing;
using System.IO;
using System.Windows.Forms;

static class Program
{
    [STAThread]
    static int Main(string[] args)
    {
        string pipe = null, render = null;
        int demo = 0;
        bool offscreen = false;
        for (int i = 0; i < args.Length; i++)
        {
            if (args[i] == "-pipe" && i + 1 < args.Length) pipe = args[++i];
            else if (args[i] == "-render" && i + 1 < args.Length) render = args[++i];
            else if (args[i] == "-demo" && i + 1 < args.Length) int.TryParse(args[++i], out demo);
            else if (args[i] == "-offscreen") offscreen = true;
        }
        Application.EnableVisualStyles();
        Application.SetCompatibleTextRenderingDefault(false);
        // Любая ошибка завершает программу: агент сразу запустит её заново.
        Application.SetUnhandledExceptionMode(UnhandledExceptionMode.ThrowException);
        AppDomain.CurrentDomain.UnhandledException += delegate
        {
            // Без этого упавшая блокировка оставила бы на экране пустой стол.
            Restore();
            Environment.Exit(3);
        };

        if (render != null) { Render(render); return 0; }
        if (!offscreen) Restore(); // прошлую копию могли завершить во время блокировки
        if (demo > 0) { Demo(Math.Min(demo, 60)); return 0; }
        if (pipe == null) return 2;
        Application.Run(new Desktop(pipe, offscreen));
        return 0;
    }

    static void Restore()
    {
        if (Native.InputDesktop().StartsWith(LockScreen.DesktopPrefix)) Native.ShowDefault();
    }

    static State Sample(string kind)
    {
        State s = new State();
        s.Kind = kind;
        s.Opens = "завтра в 08:00";
        s.HasCode = true;
        return s;
    }

    // Demo показывает блокировку на несколько секунд, чтобы посмотреть на неё вживую.
    static void Demo(int seconds)
    {
        Control ui = new Control();
        ui.CreateControl();
        IntPtr handle = ui.Handle;
        LockScreen locker = null;
        locker = new LockScreen(ui, false, delegate { locker.Result(false, "Это показ, код здесь не проверяется."); });
        locker.Update(Sample("limit"));
        locker.Result(false, "Это показ. Окно закроется само через " + seconds + " с.");
        Timer t = new Timer();
        t.Interval = seconds * 1000;
        t.Tick += delegate { locker.Hide(); Application.Exit(); };
        t.Start();
        Application.Run();
    }

    // Render рисует окна в файлы, ничего не показывая на экране.
    static void Render(string dir)
    {
        Directory.CreateDirectory(dir);
        LockForm lim = new LockForm(new Rectangle(-32000, -32000, 1920, 1080), true, false, delegate { });
        lim.ShowState(Sample("limit"));
        Save(lim, Path.Combine(dir, "limit.png"));

        LockForm hours = new LockForm(new Rectangle(-32000, -32000, 1366, 768), true, false, delegate { });
        hours.ShowState(Sample("hours"));
        hours.Code.Result(false, "Неверный код. Осталось попыток: 3.");
        Save(hours, Path.Combine(dir, "hours-error.png"));

        State shut = Sample("locked");
        shut.Opens = "";
        LockForm parents = new LockForm(new Rectangle(-32000, -32000, 1366, 768), true, false, delegate { });
        parents.ShowState(shut);
        Save(parents, Path.Combine(dir, "locked.png"));

        State none = Sample("limit");
        none.HasCode = false;
        LockForm nocode = new LockForm(new Rectangle(-32000, -32000, 1366, 768), true, false, delegate { });
        nocode.ShowState(none);
        Save(nocode, Path.Combine(dir, "no-code.png"));

        Save(new Toast("Осталось 10 минут", "Самое время сохраниться", true), Path.Combine(dir, "warn.png"));
        AppItem game = new AppItem();
        game.Path = @"C:\Games\game.exe";
        game.Name = "Очень длинное название игры: специальное коллекционное издание";
        game.Limit = true;
        game.Kind = "limit";
        Save(new Toast(game.Name, "Лимит исчерпан, 10 минут на завершение", true), Path.Combine(dir, "app-warn.png"));
        Save(new CodeForm(delegate { }, new List<AppItem>(), null, true), Path.Combine(dir, "code.png"));
        CodeForm choice = new CodeForm(delegate { }, new List<AppItem>(new AppItem[] { game }), null, true);
        choice.Code.Choose(game);
        Save(choice, Path.Combine(dir, "code-app.png"));
        Save(new AppForm(game, "завтра в 04:00", true, true, delegate { }), Path.Combine(dir, "app-limit.png"));
        game.Name = "Roblox";
        game.Kind = "banned";
        Save(new AppForm(game, "", false, true, delegate { }), Path.Combine(dir, "app-banned.png"));

        // Окно по щелчку на значке: у ребёнка и у родителя.
        State kid = Sample("allowed");
        kid.Remaining = 4800;
        kid.Used = 2400;
        kid.Limit = 7200;
        AppItem mine = new AppItem();
        mine.Name = "Minecraft Launcher";
        mine.Kind = "allowed";
        mine.Remaining = 1500;
        game.Kind = "banned";
        InfoForm info = new InfoForm(true, delegate { }, delegate { });
        info.Fill(kid, new List<AppItem>(new AppItem[] { mine, game }));
        Save(info, Path.Combine(dir, "info.png"));
        State mom = new State();
        mom.Parent = true;
        mom.HasCode = true;
        mom.Panel = "http://192.168.1.50:8080";
        mom.Version = "0.2.0";
        UserItem petya = new UserItem();
        petya.Name = "petya";
        petya.Kind = "allowed";
        petya.Remaining = 4800;
        petya.Present = true;
        mom.Users.Add(petya);
        InfoForm parent = new InfoForm(true, delegate { }, delegate { });
        parent.Fill(mom, new List<AppItem>());
        Save(parent, Path.Combine(dir, "info-parent.png"));
        Save(new CodeForm(delegate { }, new List<AppItem>(), mom.Users, true), Path.Combine(dir, "code-parent.png"));
        Save(new Toast("Zontik считает время", "Сколько осталось, видно на значке в трее, справа внизу. Если его не видно, он за стрелкой «^».", true), Path.Combine(dir, "hello.png"));

        // Значки: как в трее при масштабе 100, 125 и 150 процентов, и крупно.
        string[] marks = new string[] { "", "95", "45", "7", "0", "2ч", "11ч", "" };
        using (Bitmap b = new Bitmap(8 * 44 + 8, 4 * 44))
        using (Graphics g = Graphics.FromImage(b))
        {
            g.Clear(Color.FromArgb(32, 32, 32));
            int y = 8;
            foreach (int size in new int[] { 16, 20, 24, 32 })
            {
                for (int i = 0; i < marks.Length; i++)
                {
                    Color c = i == 3 || i == 4 || i == 7 ? Theme.Danger : Theme.Accent;
                    using (Icon icon = Theme.TrayIcon(c, size, marks[i])) g.DrawIcon(icon, 8 + i * 44, y);
                }
                y += 44;
            }
            b.Save(Path.Combine(dir, "tray.png"));
        }
    }

    static void Save(Form f, string path)
    {
        f.Show();
        Application.DoEvents();
        using (Bitmap b = new Bitmap(f.Width, f.Height))
        {
            f.DrawToBitmap(b, new Rectangle(0, 0, f.Width, f.Height));
            b.Save(path);
        }
        f.Hide();
    }
}
