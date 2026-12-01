// Package version holds the program's version, kept in one file (VERSION) and
// embedded. Release builds may override it with -ldflags "-X main.version=...",
// and a release only goes out if its tag matches this file.
package version

import (
	_ "embed"
	"regexp"
	"strconv"
	"strings"
)

//go:embed VERSION
var raw string

var semver = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$`)

// Current returns the version, such as "0.2.0".
func Current() string { return strings.TrimSpace(raw) }

// Valid reports whether s is a plain MAJOR.MINOR.PATCH version.
func Valid(s string) bool { return semver.MatchString(s) }

// Compare returns -1, 0 or 1 when a is older than, equal to or newer than b.
// Both must be valid versions.
func Compare(a, b string) int {
	pa, pb := semver.FindStringSubmatch(a), semver.FindStringSubmatch(b)
	if pa == nil || pb == nil {
		return 0
	}
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}
