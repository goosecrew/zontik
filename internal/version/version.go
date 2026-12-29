// Package version хранит версию сборки и умеет сравнивать версии вида 1.2.3.
package version

import (
	"regexp"
	"strconv"
	"strings"
)

// Version подставляется при сборке через -ldflags.
var Version = "0.0.0"

var pattern = regexp.MustCompile(`^(0|[1-9]\d{0,5})\.(0|[1-9]\d{0,5})\.(0|[1-9]\d{0,5})$`)

// Valid проверяет строгий формат. Версия попадает в пути к файлам, поэтому
// ничего, кроме цифр и точек, пропускать нельзя.
func Valid(v string) bool { return pattern.MatchString(v) }

// Newer сообщает, что a строго новее b. Некорректная версия никогда не новее.
func Newer(a, b string) bool {
	if !Valid(a) || !Valid(b) {
		return false
	}
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := range as {
		x, _ := strconv.Atoi(as[i])
		y, _ := strconv.Atoi(bs[i])
		if x != y {
			return x > y
		}
	}
	return false
}
