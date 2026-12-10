package apt

import "testing"

func TestCompareVersions(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"1.0", "1.0", 0},
		{"1.0", "1.1", -1},
		{"2.30", "2.4", 1},
		{"1.0.0", "1.0", 1},
		{"1.0a", "1.0", 1},
		{"1.0~rc1", "1.0", -1},
		{"1.0~~", "1.0~", -1},
		{"1.0~rc1", "1.0~rc2", -1},
		{"1.0", "1.0+b1", -1},
		{"1.0+b1", "1.0.1", -1},
		{"1.0-1", "1.0-2", -1},
		{"1.0-10", "1.0-9", 1},
		{"1.0", "1.0-0", 0},
		{"1:0.9", "2.0", 1},
		{"0:1.0", "1.0", 0},
		{"1.0-1-2", "1.0-1-10", -1}, // the revision follows the last hyphen
		{"007", "7", 0},
		{"1:2.0:1-1", "1:2.0:1-2", -1}, // a colon after the epoch's belongs to the upstream version
		{"1:2.0:1", "1:2.0", 1},
	} {
		if got := CompareVersions(c.a, c.b); got != c.want {
			t.Errorf("CompareVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
		if got := CompareVersions(c.b, c.a); got != -c.want {
			t.Errorf("CompareVersions(%q, %q) = %d, want %d", c.b, c.a, got, -c.want)
		}
	}
}

// FuzzCompareVersions checks that any two strings compare without a panic,
// and that the order is antisymmetric and agrees with itself.
func FuzzCompareVersions(f *testing.F) {
	for _, s := range []string{"1.0", "1:2.0~rc1-3", "~", "0:", "-", "1.0-", "99999999999999999999:1"} {
		f.Add(s, "1.0")
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		ab, ba := CompareVersions(a, b), CompareVersions(b, a)
		if ab != -ba || CompareVersions(a, a) != 0 {
			t.Errorf("CompareVersions(%q, %q) = %d, reversed %d", a, b, ab, ba)
		}
	})
}
