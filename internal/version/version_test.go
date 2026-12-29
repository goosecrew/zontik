package version

import "testing"

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"0.2.0", "0.1.9", true},
		{"0.10.0", "0.9.0", true},
		{"1.0.0", "1.0.0", false},
		{"0.1.0", "0.2.0", false},
		{"../evil", "0.1.0", false},
	} {
		if got := Newer(c.a, c.b); got != c.want {
			t.Errorf("Newer(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestValid(t *testing.T) {
	for _, v := range []string{"", "1.2", "1.2.3.4", "01.2.3", "1.2.3/..", "1.2.3\n", "v1.2.3"} {
		if Valid(v) {
			t.Errorf("Valid(%q) = true", v)
		}
	}
}
