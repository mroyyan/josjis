package s3

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// TestLiveS3 runs the real client against a real S3 server. It is opt-in:
//
//	JJ_S3_ENDPOINT=https://127.0.0.1:9000 JJ_S3_BUCKET=b JJ_S3_KEY=... JJ_S3_SECRET=... JJ_S3_CA=cert.pem go test -run TestLiveS3 -v
//
// The panel itself never talks to loopback addresses, so the test swaps the HTTP client for one that does.
func TestLiveS3(t *testing.T) {
	ep := os.Getenv("JJ_S3_ENDPOINT")
	if ep == "" {
		t.Skip("set JJ_S3_ENDPOINT, JJ_S3_BUCKET, JJ_S3_KEY and JJ_S3_SECRET to run against a real S3 server")
	}
	pool := x509.NewCertPool()
	if ca := os.Getenv("JJ_S3_CA"); ca != "" {
		b, err := os.ReadFile(ca)
		if err != nil || !pool.AppendCertsFromPEM(b) {
			t.Fatalf("CA file: %v", err)
		}
	}
	cl := &Client{HTTP: &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}, Timeout: 2 * time.Minute}, Now: time.Now}
	cfg := Config{Endpoint: ep, Region: "us-east-1", Bucket: os.Getenv("JJ_S3_BUCKET"), Prefix: "live/test",
		AccessKey: os.Getenv("JJ_S3_KEY"), SecretKey: os.Getenv("JJ_S3_SECRET"), PathStyle: true}
	if err := cfg.Validate(true); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, size := range []int{0, 1, 1000, 5 << 20, 30 << 20} {
		data := make([]byte, size)
		_, _ = rand.Read(data)
		name := fmt.Sprintf("obj-%d.bin.jjbk", size)
		if err := cl.Put(ctx, cfg, name, bytes.NewReader(data), int64(size)); err != nil {
			t.Fatalf("put %s: %v", name, err)
		}
		t.Logf("PUT %s sha256=%x", name, sha256.Sum256(data))
	}
	bad := cfg
	bad.SecretKey = "WrongSecretKey0123456789abcdefghijk"
	err := cl.Put(ctx, bad, "denied.bin", strings.NewReader("x"), 1)
	if err == nil {
		t.Fatal("a wrong secret was accepted")
	}
	if strings.Contains(err.Error(), bad.SecretKey) || strings.Contains(err.Error(), cfg.SecretKey) {
		t.Fatalf("the secret leaked into an error: %v", err)
	}
	t.Logf("wrong secret refused: %v", err)
	if os.Getenv("JJ_S3_KEEP") == "" {
		if err := cl.Delete(ctx, cfg, "obj-1000.bin.jjbk"); err != nil {
			t.Fatalf("delete: %v", err)
		}
		if err := cl.Delete(ctx, cfg, "never-existed.bin"); err != nil {
			t.Fatalf("deleting a missing object must not fail: %v", err)
		}
	}
}
