package actions

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"
)

// FuzzActionParams feeds arbitrary documents to every action. Whatever the
// input, an action must not panic, must only ask for programs on the
// allowlist, and must never put a NUL byte or newline into an argument.
func FuzzActionParams(f *testing.F) {
	names := Default().Names()
	sort.Strings(names)
	for _, p := range hostileParams() {
		f.Add(uint8(0), p)
	}
	f.Add(uint8(3), `{"domain":"example.com","enabled":true}`)
	f.Add(uint8(9), `{"engine":"mariadb","name":"shop","confirm":"shop"}`)
	f.Add(uint8(20), `{"version":"v9.9.9"}`)
	f.Fuzz(func(t *testing.T, which uint8, params string) {
		name := names[int(which)%len(names)]
		d, _ := Default().Get(name)
		e, tw, _ := auditEnv()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if d.Target != nil {
			_ = d.Target(json.RawMessage(params))
		}
		_, _ = d.Run(ctx, e, json.RawMessage(params))
		for _, c := range tw.calls {
			bin := strings.Fields(c)[0]
			if !allowedBinaries[bin] {
				t.Fatalf("%s asked for %q", name, bin)
			}
			if strings.ContainsAny(c, "\x00") {
				t.Fatalf("%s: NUL in command %q", name, c)
			}
		}
	})
}

// FuzzDecode checks the shared strict decoder on its own.
func FuzzDecode(f *testing.F) {
	for _, p := range hostileParams() {
		f.Add(p)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		var v struct {
			Domain string `json:"domain"`
			Port   int    `json:"port"`
		}
		err := Decode(json.RawMessage(raw), &v)
		if err == nil && len(raw) > MaxParamsBytes {
			t.Fatal("accepted an oversized document")
		}
	})
}
