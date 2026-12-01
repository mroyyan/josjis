package main

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"josjis/internal/backupcrypt"
)

func makeBackup(t *testing.T, dir string, key, data []byte) string {
	t.Helper()
	var buf bytes.Buffer
	enc, _ := backupcrypt.NewWriter(&buf, key)
	gz := gzip.NewWriter(enc)
	_, _ = gz.Write(data)
	_ = gz.Close()
	_ = enc.Close()
	p := filepath.Join(dir, "b.jjbk")
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBackupDecryptRestoresTheOriginalOffline(t *testing.T) {
	dir := t.TempDir()
	key, _ := backupcrypt.NewKey()
	in := makeBackup(t, dir, key, []byte("the data"))
	// The key can be given as the base64 text the panel shows.
	kf := filepath.Join(dir, "key.txt")
	_ = os.WriteFile(kf, []byte(base64.StdEncoding.EncodeToString(key)+"\n"), 0o600)
	out := filepath.Join(dir, "out")
	if err := runBackupDecrypt([]string{"--key", kf, "--in", in, "--out", out}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(out); string(b) != "the data" {
		t.Fatalf("got %q", b)
	}
	// It never overwrites an existing file.
	if err := runBackupDecrypt([]string{"--key", kf, "--in", in, "--out", out}); err == nil {
		t.Fatal("overwrote an existing file")
	}
	// A wrong key is refused.
	other, _ := backupcrypt.NewKey()
	_ = os.WriteFile(kf, []byte(base64.StdEncoding.EncodeToString(other)), 0o600)
	if err := runBackupDecrypt([]string{"--key", kf, "--in", in, "--out", filepath.Join(dir, "out2")}); err == nil {
		t.Fatal("decrypted with the wrong key")
	}
	if err := runBackupDecrypt([]string{"--in", in}); err == nil {
		t.Fatal("missing --key accepted")
	}
}
