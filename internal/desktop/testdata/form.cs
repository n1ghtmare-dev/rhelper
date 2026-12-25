// A window with the usual controls for TestLiveDesktop; compiled there with
// the csc.exe that every Windows has.
using System;
using System.Drawing;
using System.Windows.Forms;

static class TestForm {
    static Label log;
    static Form form;
    static void Note(string s) { log.Text = "журнал: " + s; }
    static T Add<T>(string text, int x, int y, int w) where T : Control, new() {
        var c = new T { Text = text, Location = new Point(x, y), Width = w };
        form.Controls.Add(c);
        return c;
    }
    [STAThread] static void Main() {
        Application.EnableVisualStyles();
        form = new Form { Text = "RHelper test form", Width = 520, Height = 420, StartPosition = FormStartPosition.CenterScreen };
        Add<Label>("Имя", 20, 40, 80);
        var name = Add<TextBox>("", 110, 36, 250); name.AccessibleName = "Имя";
        var secret = Add<TextBox>("hunter2", 110, 66, 250); secret.AccessibleName = "Пароль"; secret.UseSystemPasswordChar = true;
        var check = Add<CheckBox>("Согласен", 20, 100, 150);
        check.CheckedChanged += (s, e) => Note("флажок " + check.Checked);
        var later = Add<Button>("Готово позже", 220, 130, 160); later.Visible = false;
        later.Click += (s, e) => Note("позже, имя=" + name.Text);
        var timer = new Timer { Interval = 1000 };
        timer.Tick += (s, e) => { timer.Stop(); later.Visible = true; };
        Add<Button>("Показать через секунду", 20, 130, 180).Click += (s, e) => timer.Start();
        int dialogs = 0;
        Add<Button>("Диалог…", 20, 170, 120).Click += (s, e) => {
            dialogs++;
            using (var d = new Form { Text = "Вопрос", Width = 300, Height = 160 }) {
                var b = new Button { Text = "Закрыть вопрос", Width = 140, Location = new Point(60, 40) };
                b.Click += (s2, e2) => d.Close();
                d.Controls.Add(b);
                d.ShowDialog(form);
            }
            Note("диалог закрыт, всего " + dialogs);
        };
        Add<Button>("Выключена", 160, 170, 120).Enabled = false;
        Add<Button>("Дубль", 20, 210, 80);
        Add<Button>("Дубль", 120, 210, 80);
        Add<Button>("Мышь", 220, 210, 80).MouseDown += (s, e) => Note("мышь " + e.Button);
        log = Add<Label>("журнал:", 20, 330, 460);
        var menu = new MenuStrip();
        var file = new ToolStripMenuItem("&Файл");
        var item = new ToolStripMenuItem("&Очистить имя") { ShortcutKeys = Keys.Control | Keys.L };
        item.Click += (s, e) => { name.Text = ""; Note("имя очищено"); };
        file.DropDownItems.Add(item);
        menu.Items.Add(file);
        form.Controls.Add(menu);
        Application.Run(form);
    }
}
