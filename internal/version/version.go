// Package version holds the program's version, kept in one file (VERSION) and
// embedded. Release builds may override it with -ldflags "-X main.version=...",
// and a release only goes out if its tag matches this file.
package version

import (
	_ "embed"
	"regexp"
	"strings"
)

//go:embed VERSION
var raw string

var semver = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$`)

// Current returns the version, such as "0.2.0".
func Current() string { return strings.TrimSpace(raw) }

// Valid reports whether s is a plain MAJOR.MINOR.PATCH version.
func Valid(s string) bool { return semver.MatchString(s) }
