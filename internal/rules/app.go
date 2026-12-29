package rules

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// AppWarning: за сколько предупреждать о конце времени программы.
	AppWarning = 5 * time.Minute
	// AppGrace: сколько даётся, чтобы доиграть и сохраниться, когда лимит вышел.
	AppGrace = 10 * time.Minute

	maxAppPath = 1000
)

const (
	Grace  State = "grace"  // лимит вышел, идут минуты на завершение
	Banned State = "banned" // программа запрещена полностью
)

// App: ограничения одной программы. Она определяется по полному пути к exe.
type App struct {
	Path string `json:"path"`
	Name string `json:"name"`
	// LimitMinutes, From и To значат то же, что в Settings.
	LimitMinutes int  `json:"limit_minutes,omitempty"`
	From         int  `json:"from,omitempty"`
	To           int  `json:"to,omitempty"`
	Banned       bool `json:"banned,omitempty"`
}

var (
	exePath = regexp.MustCompile(`(?i)^([a-z]:\\|\\\\[^\\]+\\)[^<>:"/|?*\x00-\x1f]+\.exe$`)
	// Папки с номером версии: app-1.0.9, version-0123abcd, 1.2.3.
	versionDir = regexp.MustCompile(`\\(app-|version-|v)?\d+(\.\d+)+\\|\\version-[0-9a-f]+\\`)
	// Программы из Microsoft Store: Имя_1.2.3.0_x64__издатель.
	storeDir = regexp.MustCompile(`(\\windowsapps\\[^\\_]+)_[^\\]*_([^\\_]+\\)`)
)

// AppKey приводит путь к виду для сравнения. Регистр не важен. Номер версии в
// имени папки тоже: Roblox, Discord и программы из Store меняют его с каждым
// обновлением, и ограничение незаметно перестало бы действовать.
func AppKey(path string) string {
	k := strings.ToLower(strings.ReplaceAll(strings.Trim(strings.TrimSpace(path), `"`), "/", `\`))
	k = strings.TrimPrefix(k, `\\?\`)
	k = storeDir.ReplaceAllString(k, `${1}_*_${2}`)
	return versionDir.ReplaceAllString(k, `\*\`)
}

// ValidAppPath проверяет, что это полный путь к exe.
func ValidAppPath(path string) bool {
	return len(path) <= maxAppPath && utf8.ValidString(path) && exePath.MatchString(path)
}

func (a App) Validate() error {
	if !ValidAppPath(a.Path) {
		return errors.New(`нужен полный путь к программе, например C:\Games\game.exe`)
	}
	return a.settings(Settings{}).Validate()
}

// Limited: есть хотя бы одно ограничение.
func (a App) Limited() bool { return a.Banned || a.LimitMinutes > 0 || a.From != a.To }

// settings переводит ограничения в общий вид. Новый день у программ начинается
// вместе с общим.
func (a App) settings(s Settings) Settings {
	return Settings{LimitMinutes: a.LimitMinutes, From: a.From, To: a.To, ResetHour: s.ResetHour}
}

// capped: время за день конечно. У запрещённой программы это только добавленное.
func (a App) capped() bool { return a.Banned || a.LimitMinutes > 0 }

func (a App) limit() time.Duration {
	if a.Banned {
		return 0
	}
	return time.Duration(a.LimitMinutes) * time.Minute
}

// AppUsage: время программы за текущий день. День сменяет владелец, вместе с Usage.
type AppUsage struct {
	// Active расходует лимит, Extra нет: это разовое окно и минуты на завершение.
	Active time.Duration `json:"active,omitempty"`
	Extra  time.Duration `json:"extra,omitempty"`
	// Bonus: на сколько вырос лимит на сегодня.
	Bonus     time.Duration `json:"bonus,omitempty"`
	WindowEnd time.Time     `json:"window_end,omitzero"`
	GraceEnd  time.Time     `json:"grace_end,omitzero"`
}

// Grant: сколько времени даёт родитель. Заполнено одно из Minutes и Until.
type Grant struct {
	Minutes int `json:"minutes,omitempty"`
	// Until: «чч:мм» по часам компьютера ребёнка.
	Until string `json:"until,omitempty"`
	// Limit: прибавить минуты к лимиту на сегодня, а не дать их подряд.
	Limit bool `json:"limit,omitempty"`
}

func (g Grant) Validate() error {
	if g.Until != "" {
		if _, err := time.Parse("15:04", g.Until); err != nil || g.Minutes != 0 || g.Limit {
			return errors.New("некорректное время окончания")
		}
		return nil
	}
	if g.Minutes < 1 || g.Minutes > MaxExtension {
		return errors.New("продлить можно на время от 1 минуты до 12 часов")
	}
	return nil
}

func (g Grant) String() string {
	switch {
	case g.Until != "":
		return "разрешено до " + g.Until
	case g.Limit:
		return fmt.Sprintf("лимит на сегодня больше на %d мин", g.Minutes)
	}
	return fmt.Sprintf("продление на %d мин", g.Minutes)
}

// Status говорит, можно ли сейчас пользоваться программой. s: общие настройки.
func (u *AppUsage) Status(a App, s Settings, now time.Time) Status {
	set, left := a.settings(s), a.limit()+u.Bonus-u.Active
	if u.WindowEnd.After(now) {
		end := u.WindowEnd.In(now.Location())
		if !end.Before(set.nextReset(now)) {
			left = a.limit()
		}
		rest := u.rest(a, set, end, left)
		if rest != Unlimited {
			rest += end.Sub(now)
		}
		return Status{Extended, rest}
	}
	switch {
	case a.Banned && u.Bonus == 0:
		return Status{State: Banned}
	case !set.hoursOpen(now):
		return Status{State: Hours}
	case a.capped() && left <= 0:
		grace := AppGrace // ещё не начались: лимит уменьшили, а программу не открывали
		if !u.GraceEnd.IsZero() {
			grace = u.GraceEnd.Sub(now)
		}
		if grace > 0 {
			if set.From != set.To {
				grace = min(grace, set.nextClose(now).Sub(now))
			}
			return Status{Grace, grace}
		}
		if a.Banned {
			return Status{State: Banned}
		}
		return Status{State: Limit}
	}
	return Status{Allowed, u.rest(a, set, now, left)}
}

// rest: сколько программой можно пользоваться с момента t без перерыва.
func (u *AppUsage) rest(a App, set Settings, t time.Time, left time.Duration) time.Duration {
	if !a.capped() {
		return set.span(t, 0, 1)
	}
	if !set.hoursOpen(t) || left <= 0 {
		return 0
	}
	if set.From != set.To {
		left = min(left, set.nextClose(t).Sub(t))
	}
	reset := set.nextReset(t)
	if left < reset.Sub(t) || a.Banned {
		return min(left, reset.Sub(t))
	}
	return reset.Sub(t) + set.span(reset, set.limit(), 0)
}

// Opens говорит, когда закрытая программа откроется сама. Нулевое время: никогда.
func (u *AppUsage) Opens(a App, s Settings, now time.Time) time.Time {
	if a.Banned {
		return time.Time{}
	}
	set, t := a.settings(s), now
	if a.capped() && u.Active >= a.limit()+u.Bonus {
		t = set.nextReset(now)
	}
	if !set.hoursOpen(t) {
		t = set.nextOpen(t)
	}
	return t
}

// Spend записывает время, пока окно программы на переднем плане.
func (u *AppUsage) Spend(a App, s Settings, now time.Time, step time.Duration) {
	switch u.Status(a, s, now).State {
	case Extended:
		u.Extra += step
	case Grace:
		if u.GraceEnd.IsZero() {
			u.GraceEnd = now.Add(AppGrace).UTC()
		}
		u.Extra += step
	case Allowed:
		u.Active += step
		u.GraceEnd = time.Time{}
		if a.capped() && u.Active >= a.limit()+u.Bonus {
			u.GraceEnd = now.Add(AppGrace).UTC()
		}
	}
}

// Extend даёт программе время. Общего времени оно не прибавляет.
func (u *AppUsage) Extend(a App, s Settings, now time.Time, g Grant) error {
	if err := g.Validate(); err != nil {
		return err
	}
	if !a.Limited() {
		return errors.New("Программа сейчас не ограничена.")
	}
	set := a.settings(s)
	reset := set.nextReset(now)
	if g.Limit {
		switch {
		case !a.capped():
			return errors.New("У программы нет дневного лимита, выберите время подряд.")
		case !set.hoursOpen(now):
			return errors.New("Сейчас у программы запрещённые часы, выберите время подряд.")
		}
		// Лимит могли уменьшить ниже потраченного: считаем от большего, чтобы
		// добавленные минуты действительно можно было использовать.
		u.Bonus = max(u.Bonus, u.Active-a.limit()) + time.Duration(g.Minutes)*time.Minute
		u.GraceEnd = time.Time{}
		return nil
	}
	end := now
	if g.Until != "" {
		t, _ := time.Parse("15:04", g.Until)
		y, m, d := now.Date()
		if end = time.Date(y, m, d, t.Hour(), t.Minute(), 0, 0, now.Location()); !end.After(now) {
			end = time.Date(y, m, d+1, t.Hour(), t.Minute(), 0, 0, now.Location())
		}
		if end.After(reset) {
			return errors.New("Это время сегодня уже прошло.")
		}
	} else {
		if u.WindowEnd.After(now) {
			end = u.WindowEnd
		}
		end = end.Add(time.Duration(g.Minutes) * time.Minute)
	}
	if end.After(reset) {
		end = reset
	}
	u.WindowEnd = end.UTC()
	return nil
}
