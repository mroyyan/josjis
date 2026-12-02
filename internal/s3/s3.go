// Package s3 is a small client for S3-compatible storage (Amazon S3,
// Backblaze B2, Wasabi, Cloudflare R2, MinIO and others): upload, delete and
// list one bucket, signed with AWS Signature Version 4. It uses only the
// standard library, and it is meant to run in a sandboxed process of its own.
package s3

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
)

// MaxObject is the largest object one PUT may carry (the S3 limit).
const MaxObject = 5 << 30

// Config says where the backups go. The secret never leaves the machine that
// uses it, and is never part of an error message.
type Config struct {
	Endpoint  string `json:"endpoint"` // https://s3.eu-central-1.amazonaws.com
	Region    string `json:"region"`   // eu-central-1
	Bucket    string `json:"bucket"`
	Prefix    string `json:"prefix"` // folder inside the bucket, without a leading slash
	AccessKey string `json:"access_key"`
	SecretKey string `json:"secret_key"`
	// PathStyle puts the bucket in the path (https://host/bucket/key) instead of the host name.
	PathStyle bool `json:"path_style"`
}

var (
	bucketRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	regionRe = regexp.MustCompile(`^[a-z0-9-]{2,30}$`)
	prefixRe = regexp.MustCompile(`^([A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*)?$`)
	keyIDRe  = regexp.MustCompile(`^[A-Za-z0-9/+=_.-]{8,128}$`)
	objectRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,200}$`)
)

// Validate checks the fields that make up a request. Secret may be empty when
// only the other fields are checked.
func (c Config) Validate(needSecret bool) error {
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("the address must be an https:// address without a path, for example https://s3.eu-central-1.amazonaws.com")
	}
	if h := u.Hostname(); h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return errors.New("the address must be a public storage service")
	}
	if !regionRe.MatchString(c.Region) {
		return errors.New("the region is not valid, for example eu-central-1")
	}
	if !bucketRe.MatchString(c.Bucket) {
		return errors.New("the bucket name is not valid")
	}
	if !prefixRe.MatchString(c.Prefix) || len(c.Prefix) > 100 || strings.Contains(c.Prefix, "..") {
		return errors.New("the folder may use letters, digits, dot, dash, underscore and slashes between names")
	}
	if !keyIDRe.MatchString(c.AccessKey) {
		return errors.New("the access key is not valid")
	}
	if needSecret && (len(c.SecretKey) < 8 || len(c.SecretKey) > 128 || strings.ContainsAny(c.SecretKey, " \t\r\n")) {
		return errors.New("the secret key is not valid")
	}
	return nil
}

// ObjectKey is the key inside the bucket for a backup file name.
func (c Config) ObjectKey(name string) (string, error) {
	if !objectRe.MatchString(name) {
		return "", errors.New("the file name is not valid")
	}
	if c.Prefix == "" {
		return name, nil
	}
	return c.Prefix + "/" + name, nil
}

func (c Config) target(key string) (*url.URL, string) {
	u, _ := url.Parse(c.Endpoint)
	host := u.Host
	path := "/" + key
	if c.PathStyle {
		path = "/" + c.Bucket + "/" + key
	} else {
		host = c.Bucket + "." + u.Host
	}
	return &url.URL{Scheme: "https", Host: host, Path: path}, host
}

// uriEncode is the encoding SigV4 wants: everything but unreserved characters,
// with "/" kept in a path.
func uriEncode(s string, slash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch >= 'A' && ch <= 'Z', ch >= 'a' && ch <= 'z', ch >= '0' && ch <= '9', ch == '-', ch == '_', ch == '.', ch == '~':
			b.WriteByte(ch)
		case ch == '/' && !slash:
			b.WriteByte(ch)
		default:
			fmt.Fprintf(&b, "%%%02X", ch)
		}
	}
	return b.String()
}

func hmacSHA(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

func signingKey(secret, date, region, service string) []byte {
	k := hmacSHA([]byte("AWS4"+secret), date)
	k = hmacSHA(k, region)
	k = hmacSHA(k, service)
	return hmacSHA(k, "aws4_request")
}

const unsigned = "UNSIGNED-PAYLOAD"

// sign adds the Authorization header. The body is not hashed (it may be many
// gigabytes and is streamed); the connection is https.
func (c Config) sign(req *http.Request, host string, now time.Time) {
	date := now.UTC().Format("20060102")
	stamp := now.UTC().Format("20060102T150405Z")
	req.Header.Set("x-amz-date", stamp)
	req.Header.Set("x-amz-content-sha256", unsigned)
	req.Host = host
	canonHeaders := "host:" + host + "\nx-amz-content-sha256:" + unsigned + "\nx-amz-date:" + stamp + "\n"
	signed := "host;x-amz-content-sha256;x-amz-date"
	q := req.URL.Query()
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var qs []string
	for _, k := range keys {
		for _, v := range q[k] {
			qs = append(qs, uriEncode(k, true)+"="+uriEncode(v, true))
		}
	}
	canon := strings.Join([]string{req.Method, uriEncode(req.URL.Path, false), strings.Join(qs, "&"), canonHeaders, signed, unsigned}, "\n")
	scope := date + "/" + c.Region + "/s3/aws4_request"
	sum := sha256.Sum256([]byte(canon))
	toSign := "AWS4-HMAC-SHA256\n" + stamp + "\n" + scope + "\n" + hex.EncodeToString(sum[:])
	sig := hex.EncodeToString(hmacSHA(signingKey(c.SecretKey, date, c.Region, "s3"), toSign))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+c.AccessKey+"/"+scope+", SignedHeaders="+signed+", Signature="+sig)
}

// Client makes the requests. Its dialer refuses addresses nobody should reach
// from a backup job: loopback, link-local (cloud metadata) and unspecified.
type Client struct {
	HTTP *http.Client
	Now  func() time.Time
}

// New returns a client with sane limits.
func New() *Client {
	d := &net.Dialer{Timeout: 20 * time.Second, Control: func(network, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		if ip := net.ParseIP(host); ip != nil && (ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast()) {
			return errors.New("that address is not allowed")
		}
		return nil
	}}
	tr := &http.Transport{DialContext: d.DialContext, TLSHandshakeTimeout: 20 * time.Second, ResponseHeaderTimeout: 10 * time.Minute, MaxIdleConns: 1}
	return &Client{HTTP: &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, Now: time.Now}
}

func (cl *Client) now() time.Time {
	if cl.Now != nil {
		return cl.Now()
	}
	return time.Now()
}

func (cl *Client) do(ctx context.Context, c Config, method, key string, q url.Values, body io.Reader, size int64) (*http.Response, error) {
	u, host := c.target(key)
	if q != nil {
		u.RawQuery = q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.ContentLength = size
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	c.sign(req, host, cl.now())
	return cl.HTTP.Do(req)
}

// failure turns a response into an error without echoing anything secret.
func failure(res *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(res.Body, 2048))
	var e struct {
		Code    string `xml:"Code"`
		Message string `xml:"Message"`
	}
	_ = xml.Unmarshal(b, &e)
	msg := fmt.Sprintf("the storage answered %d", res.StatusCode)
	if e.Code != "" && regexp.MustCompile(`^[A-Za-z0-9]{1,60}$`).MatchString(e.Code) {
		msg += " (" + e.Code + ")"
	}
	return errors.New(msg)
}

// Put uploads one object.
func (cl *Client) Put(ctx context.Context, c Config, name string, r io.Reader, size int64) error {
	if size > MaxObject {
		return errors.New("the file is larger than 5 GB, which one upload cannot carry")
	}
	key, err := c.ObjectKey(name)
	if err != nil {
		return err
	}
	res, err := cl.do(ctx, c, http.MethodPut, key, nil, r, size)
	if err != nil {
		return fmt.Errorf("the storage could not be reached: %s", shorten(err))
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return failure(res)
	}
	return nil
}

// Delete removes one object.
func (cl *Client) Delete(ctx context.Context, c Config, name string) error {
	key, err := c.ObjectKey(name)
	if err != nil {
		return err
	}
	res, err := cl.do(ctx, c, http.MethodDelete, key, nil, nil, 0)
	if err != nil {
		return fmt.Errorf("the storage could not be reached: %s", shorten(err))
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 && res.StatusCode != http.StatusNotFound {
		return failure(res)
	}
	return nil
}

func shorten(err error) string {
	s := err.Error()
	if len(s) > 120 {
		s = s[:120]
	}
	return s
}
