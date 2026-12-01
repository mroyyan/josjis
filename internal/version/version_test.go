package version

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func parts(t *testing.T, v string) [3]int {
	t.Helper()
	var out [3]int
	for i, p := range strings.Split(v, ".") {
		n, err := strconv.Atoi(p)
		if err != nil {
			t.Fatalf("%q: %v", v, err)
		}
		out[i] = n
	}
	return out
}

func TestVersionIsPlainSemver(t *testing.T) {
	if !Valid(Current()) {
		t.Fatalf("VERSION %q is not MAJOR.MINOR.PATCH", Current())
	}
	for _, bad := range []string{"", "1", "1.2", "v1.2.3", "1.2.3-rc1", "01.2.3", "1.2.3.4", "a.b.c"} {
		if Valid(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

// The changelog is how the version is kept honest: every version has an entry,
// newest first, and the newest one is the version in VERSION.
func TestChangelogMatchesVersion(t *testing.T) {
	b, err := os.ReadFile("../../CHANGELOG.md")
	if err != nil {
		t.Fatal(err)
	}
	heads := regexp.MustCompile(`(?m)^## \[(\d+\.\d+\.\d+)\] - \d{4}-\d{2}-\d{2}$`).FindAllStringSubmatch(string(b), -1)
	if len(heads) == 0 {
		t.Fatal("CHANGELOG.md has no version entries")
	}
	if heads[0][1] != Current() {
		t.Fatalf("newest changelog entry is %s but VERSION is %s: bump one to match the other", heads[0][1], Current())
	}
	for i := 1; i < len(heads); i++ {
		a, b := parts(t, heads[i-1][1]), parts(t, heads[i][1])
		if !(a[0] > b[0] || (a[0] == b[0] && (a[1] > b[1] || (a[1] == b[1] && a[2] > b[2])))) {
			t.Errorf("changelog is not newest first: %s before %s", heads[i-1][1], heads[i][1])
		}
	}
}

func TestCompare(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{{"0.9.1", "0.10.0", -1}, {"0.10.0", "0.9.1", 1}, {"1.0.0", "1.0.0", 0}, {"1.2.3", "1.2.4", -1}, {"2.0.0", "1.99.99", 1}, {"x", "1.0.0", 0}}
	for _, c := range cases {
		if got := Compare(c.a, c.b); got != c.want {
			t.Errorf("Compare(%s,%s)=%d", c.a, c.b, got)
		}
	}
}
