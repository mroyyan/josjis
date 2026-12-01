package actions

import (
	"context"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"testing"
)

// bigRunner answers like a command that prints far more than the normal
// output limit, through the streaming interface only.
type bigRunner struct {
	secRunner
	payload string
}

func (b *bigRunner) RunStream(ctx context.Context, bin string, w io.Writer, args ...string) error {
	b.calls = append(b.calls, bin+" "+strings.Join(args, " "))
	_, err := io.WriteString(w, b.payload)
	return err
}

func TestAnswersLargerThanTheRunnerLimitAreNotTruncated(t *testing.T) {
	s := wpSecEnv()
	// A checksum list of about 300 KB, like the real one.
	sums := map[string]string{}
	for i := 0; i < 4000; i++ {
		sums["wp-includes/file-number-"+strings.Repeat("x", 40)+string(rune('a'+i%26))+strings.Repeat("y", i%7)+strconv.Itoa(i)+".php"] = md5hex(strconv.Itoa(i))
	}
	doc, _ := json.Marshal(map[string]any{"checksums": sums})
	if len(doc) < 2*maxOutput {
		t.Fatalf("test payload is only %d bytes", len(doc))
	}
	b := &bigRunner{secRunner: *s.r, payload: string(doc)}
	b.fs = s.fs
	s.Env.Run = b
	res, err := secCall(WordPressVerify, s.Env, `{"domain":"blog.example.com"}`)
	if err != nil {
		t.Fatalf("a large answer failed: %v", err)
	}
	out, _ := json.Marshal(res)
	if !strings.Contains(string(out), `"version":"6.8.1"`) {
		t.Fatalf("%s", out)
	}
}
