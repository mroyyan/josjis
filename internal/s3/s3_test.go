package s3

import (
	"bytes"
	"context"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSigningKeyMatchesTheDocumentedExample(t *testing.T) {
	// From the AWS Signature Version 4 documentation.
	got := hex.EncodeToString(signingKey("wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", "20150830", "us-east-1", "iam"))
	if got != "c4afb1cc5771d871763a393e44b703571b55cc28424d1a5e86da6ed3c154a4b9" {
		t.Fatalf("signing key %s", got)
	}
}

func goodConfig(endpoint string) Config {
	return Config{Endpoint: endpoint, Region: "eu-central-1", Bucket: "my-backups", Prefix: "josjis/web1", AccessKey: "AKIAEXAMPLE1234", SecretKey: "s3cr3t-s3cr3t-key", PathStyle: true}
}

func TestPutSignsAndStreamsTheFile(t *testing.T) {
	var gotAuth, gotPath, gotMethod string
	var gotBody []byte
	var gotLen int64
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath, gotMethod, gotLen = r.Header.Get("Authorization"), r.URL.Path, r.Method, r.ContentLength
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(200)
	}))
	defer srv.Close()
	cl := &Client{HTTP: srv.Client(), Now: func() time.Time { return time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC) }}
	c := goodConfig(srv.URL)
	data := bytes.Repeat([]byte("x"), 5000)
	if err := cl.Put(context.Background(), c, "sites-20261202-030000.tar.gz.jjbk", bytes.NewReader(data), int64(len(data))); err != nil {
		t.Fatal(err)
	}
	if gotMethod != "PUT" || gotPath != "/my-backups/josjis/web1/sites-20261202-030000.tar.gz.jjbk" || gotLen != 5000 || !bytes.Equal(gotBody, data) {
		t.Fatalf("%s %s %d", gotMethod, gotPath, gotLen)
	}
	for _, want := range []string{"AWS4-HMAC-SHA256 Credential=AKIAEXAMPLE1234/20261202/eu-central-1/s3/aws4_request", "SignedHeaders=host;x-amz-content-sha256;x-amz-date", "Signature="} {
		if !strings.Contains(gotAuth, want) {
			t.Errorf("authorization lacks %q: %s", want, gotAuth)
		}
	}
	if strings.Contains(gotAuth, c.SecretKey) {
		t.Fatal("the secret is in the request")
	}
}

func TestErrorsNeverCarryTheSecretOrTheBody(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		_, _ = w.Write([]byte(`<Error><Code>SignatureDoesNotMatch</Code><Message>secret s3cr3t-s3cr3t-key is wrong</Message></Error>`))
	}))
	defer srv.Close()
	cl := &Client{HTTP: srv.Client()}
	err := cl.Put(context.Background(), goodConfig(srv.URL), "a.jjbk", strings.NewReader("x"), 1)
	if err == nil || strings.Contains(err.Error(), "s3cr3t") || !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "SignatureDoesNotMatch") {
		t.Fatalf("%v", err)
	}
}

func TestValidateRefusesWhatShouldNeverBeUsed(t *testing.T) {
	ok := goodConfig("https://s3.example.com")
	if err := ok.Validate(true); err != nil {
		t.Fatal(err)
	}
	bad := map[string]func(*Config){
		"http":          func(c *Config) { c.Endpoint = "http://s3.example.com" },
		"path":          func(c *Config) { c.Endpoint = "https://s3.example.com/x" },
		"userinfo":      func(c *Config) { c.Endpoint = "https://a:b@s3.example.com" },
		"localhost":     func(c *Config) { c.Endpoint = "https://localhost" },
		"bucket upper":  func(c *Config) { c.Bucket = "My_Bucket" },
		"bucket slash":  func(c *Config) { c.Bucket = "a/b" },
		"prefix dotdot": func(c *Config) { c.Prefix = "a/../b" },
		"prefix lead":   func(c *Config) { c.Prefix = "/abs" },
		"prefix space":  func(c *Config) { c.Prefix = "a b" },
		"region":        func(c *Config) { c.Region = "EU CENTRAL" },
		"key":           func(c *Config) { c.AccessKey = "a b" },
		"secret short":  func(c *Config) { c.SecretKey = "x" },
		"secret nl":     func(c *Config) { c.SecretKey = "abcdefgh\nx" },
	}
	for name, mut := range bad {
		c := ok
		mut(&c)
		if err := c.Validate(true); err == nil {
			t.Errorf("accepted: %s", name)
		}
	}
	for _, n := range []string{"../x", "a/b", "a b", "", strings.Repeat("a", 201), "a\nb"} {
		if _, err := ok.ObjectKey(n); err == nil {
			t.Errorf("accepted object name %q", n)
		}
	}
}

func TestTheDialerRefusesLoopbackAndMetadataAddresses(t *testing.T) {
	cl := New()
	c := goodConfig("https://127.0.0.1:1")
	if err := cl.Put(context.Background(), c, "a.jjbk", strings.NewReader("x"), 1); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("loopback: %v", err)
	}
	c = goodConfig("https://169.254.169.254")
	if err := cl.Put(context.Background(), c, "a.jjbk", strings.NewReader("x"), 1); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("metadata: %v", err)
	}
}

func TestVirtualHostStyleUsesTheBucketInTheHost(t *testing.T) {
	c := goodConfig("https://s3.example.com")
	c.PathStyle = false
	u, host := c.target("josjis/web1/a.jjbk")
	if host != "my-backups.s3.example.com" || u.Path != "/josjis/web1/a.jjbk" {
		t.Fatalf("%s %s", host, u.Path)
	}
}
