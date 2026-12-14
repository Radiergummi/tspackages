package apt

import (
	"strconv"
	"strings"
)

// CompareVersions orders two Debian versions as dpkg does: by epoch, then
// upstream version, then revision (after the last hyphen). It returns -1, 0
// or 1. "1.0" and "1.0-0" are equal, as are "0:1.0" and "1.0".
func CompareVersions(a, b string) int {
	ea, ua, ra := splitVersion(a)
	eb, ub, rb := splitVersion(b)
	if ea != eb {
		if ea < eb {
			return -1
		}
		return 1
	}
	if c := compareFragment(ua, ub); c != 0 {
		return c
	}
	return compareFragment(ra, rb)
}

// splitVersion returns v's epoch (0 when it has none), upstream version and
// revision.
func splitVersion(v string) (epoch uint64, upstream, revision string) {
	if e, rest, ok := strings.Cut(v, ":"); ok && epochRE.MatchString(e) {
		n, err := strconv.ParseUint(e, 10, 64)
		if err != nil {
			n = ^uint64(0) // overflow: larger than any epoch that parses
		}
		epoch, v = n, rest
	}
	if i := strings.LastIndexByte(v, '-'); i >= 0 {
		return epoch, v[:i], v[i+1:]
	}
	return epoch, v, ""
}

// compareFragment is dpkg's verrevcmp: alternating runs of non-digits,
// compared character by character with '~' before everything (even the end)
// and letters before other characters, and runs of digits, compared as
// numbers.
func compareFragment(a, b string) int {
	for a != "" || b != "" {
		for (a != "" && !isDigit(a[0])) || (b != "" && !isDigit(b[0])) {
			ca, cb := charOrder(a), charOrder(b)
			if ca != cb {
				return sign(ca - cb)
			}
			a, b = a[1:], b[1:]
		}
		da, db := digitRun(a), digitRun(b)
		a, b = a[len(da):], b[len(db):]
		da, db = strings.TrimLeft(da, "0"), strings.TrimLeft(db, "0")
		if len(da) != len(db) {
			return sign(len(da) - len(db))
		}
		if c := strings.Compare(da, db); c != 0 {
			return c
		}
	}
	return 0
}

// charOrder is the weight of s's first character in a non-digit run: the end
// of the run (or of s) weighs 0, '~' less, letters their code, anything else
// more than every letter.
func charOrder(s string) int {
	switch {
	case s == "" || isDigit(s[0]):
		return 0
	case s[0] == '~':
		return -1
	case s[0] >= 'A' && s[0] <= 'Z' || s[0] >= 'a' && s[0] <= 'z':
		return int(s[0])
	default:
		return int(s[0]) + 256
	}
}

func digitRun(s string) string {
	i := 0
	for i < len(s) && isDigit(s[i]) {
		i++
	}
	return s[:i]
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}
