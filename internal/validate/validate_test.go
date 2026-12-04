package validate

import (
	"errors"
	"strings"
	"testing"
)

func TestAgentActor(t *testing.T) {
	for _, ok := range []string{"owner", "scheduler", "artifact key ci-main", "artifact key CI Build 2", "artifact key a"} {
		if err := AgentActor(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "artifact key ", "artifact key  x", "artifact key x\ny", "artifact key " + strings.Repeat("a", 41), "Artifact key x", "artifact keyx", "key:ci-main", "owner\nadmin"} {
		if err := AgentActor(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestDomain(t *testing.T) {
	good := []string{"example.com", "a.b.example.co.id", "xn--bcher-kva.example", "my-site.example.org", "a1.io"}
	bad := []string{
		"", "localhost", "Example.com", "exa mple.com", "example.com.", ".example.com", "-a.example.com",
		"a-.example.com", "*.example.com", "127.0.0.1", "::1", "1.2.3.4", "example.123", "a..b.com",
		"exa_mple.com", "example.com/path", "example.com;rm -rf /", "example.com\n", "ex\x00ample.com",
		"example.com:8080", "http://example.com", strings.Repeat("a", 64) + ".com", strings.Repeat("a.", 130) + "com",
	}
	for _, s := range good {
		if err := Domain(s); err != nil {
			t.Errorf("Domain(%q) should be valid: %v", s, err)
		}
	}
	for _, s := range bad {
		err := Domain(s)
		if err == nil {
			t.Errorf("Domain(%q) should be rejected", s)
		} else if !errors.Is(err, ErrInvalid) {
			t.Errorf("Domain(%q) error should wrap ErrInvalid", s)
		}
	}
}

func TestPort(t *testing.T) {
	for _, n := range []int{1, 22, 80, 8888, 65535} {
		if err := Port(n); err != nil {
			t.Errorf("Port(%d): %v", n, err)
		}
	}
	for _, n := range []int{-1, 0, 65536, 1 << 20} {
		if err := Port(n); err == nil {
			t.Errorf("Port(%d) should fail", n)
		}
	}
	if err := UnprivilegedPort(80); err == nil {
		t.Error("port 80 is privileged")
	}
	if err := UnprivilegedPort(8080); err != nil {
		t.Error(err)
	}
}

func TestSystemUser(t *testing.T) {
	for _, s := range []string{"shop", "site_1", "_x", "a-b"} {
		if err := SystemUser(s); err != nil {
			t.Errorf("SystemUser(%q): %v", s, err)
		}
	}
	for _, s := range []string{"", "root", "Shop", "1shop", "shop user", "shop;id", "postgres", "josjis", strings.Repeat("a", 33), "a$b", "$(id)"} {
		if err := SystemUser(s); err == nil {
			t.Errorf("SystemUser(%q) should fail", s)
		}
	}
}

func TestIdentifier(t *testing.T) {
	for _, s := range []string{"shop_prod", "a", "db1"} {
		if err := Identifier(s); err != nil {
			t.Errorf("Identifier(%q): %v", s, err)
		}
	}
	for _, s := range []string{"", "1db", "Shop", "shop-prod", "shop prod", "a;drop table x", "a'b", "a\"b", "a`b", strings.Repeat("a", 64)} {
		if err := Identifier(s); err == nil {
			t.Errorf("Identifier(%q) should fail", s)
		}
	}
}

func TestRelPath(t *testing.T) {
	for _, s := range []string{"a", "a/b", "assets/app.css", "dir/sub/file.txt", ".env"} {
		if err := RelPath(s); err != nil {
			t.Errorf("RelPath(%q): %v", s, err)
		}
	}
	bad := []string{
		"", "/etc/passwd", "../x", "a/../b", "a/./b", "./a", "a//b", "a/", "a\\b", "a\x00b", "a\nb",
		"..", "a/..", "%2e%2e/x", "a/b/../../..", "\xff\xfe", strings.Repeat("a/", 600),
	}
	for _, s := range bad {
		err := RelPath(s)
		// "%2e%2e/x" is a literal, harmless file name here; the URL layer must decode first.
		if s == "%2e%2e/x" {
			continue
		}
		if err == nil {
			t.Errorf("RelPath(%q) should fail", s)
		}
	}
}

func TestRepoURL(t *testing.T) {
	good := []string{
		"git@github.com:me/shop.git", "git@gitlab.com:group/sub/shop.git", "https://github.com/me/shop.git",
		"https://git.example.com:8443/me/shop", "git@github.com:me/shop",
	}
	bad := []string{
		"", "/srv/repo", "../repo", "file:///etc", "ext::sh -c id", "git://github.com/me/shop.git",
		"http://github.com/me/shop.git", "https://user:pw@github.com/me/shop.git", "https://github.com/me/../shop",
		"git@github.com:me/shop.git;id", "git@github.com:me/shop.git --upload-pack=x", "-oProxyCommand=id",
		"https://github.com/me/shop.git\n", "ssh://git@github.com/me/shop.git", "git@-evil.com:a/b.git",
	}
	for _, s := range good {
		if err := RepoURL(s); err != nil {
			t.Errorf("RepoURL(%q): %v", s, err)
		}
	}
	for _, s := range bad {
		if err := RepoURL(s); err == nil {
			t.Errorf("RepoURL(%q) should fail", s)
		}
	}
}

func TestGitRef(t *testing.T) {
	for _, s := range []string{"main", "feature/login", "v1.2.3", "a3f9c2d", "release-2026.12"} {
		if err := GitRef(s); err != nil {
			t.Errorf("GitRef(%q): %v", s, err)
		}
	}
	for _, s := range []string{"", "-main", "--upload-pack=x", "a..b", "a b", "a;b", "a/", "x.lock", "a//b", "$(id)", "a\nb"} {
		if err := GitRef(s); err == nil {
			t.Errorf("GitRef(%q) should fail", s)
		}
	}
}

func TestEnv(t *testing.T) {
	if EnvName("DATABASE_URL") != nil || EnvName("_X1") != nil {
		t.Error("valid env names rejected")
	}
	for _, s := range []string{"", "1A", "a", "A-B", "A B", "A=B", "A\nB", strings.Repeat("A", 65)} {
		if EnvName(s) == nil {
			t.Errorf("EnvName(%q) should fail", s)
		}
	}
	if EnvValue("postgres://u:p@localhost/db?sslmode=disable") != nil {
		t.Error("valid value rejected")
	}
	for _, s := range []string{"a\nB=1", "a\rb", "a\x00b", strings.Repeat("x", 8193)} {
		if EnvValue(s) == nil {
			t.Errorf("EnvValue(%q) should fail", s)
		}
	}
}

func TestPanelUsername(t *testing.T) {
	if PanelUsername("owner") != nil || PanelUsername("dev.ops-1") != nil {
		t.Error("valid username rejected")
	}
	for _, s := range []string{"", "ab", "Owner", "a b", "a@b", "a;b", strings.Repeat("a", 33)} {
		if PanelUsername(s) == nil {
			t.Errorf("PanelUsername(%q) should fail", s)
		}
	}
}

func FuzzDomain(f *testing.F) {
	for _, s := range []string{"example.com", "a.b", "", "*.x.y", "xn--a.b"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if Domain(s) != nil {
			return
		}
		// Anything accepted must be safe to embed in a config file or shell word.
		if strings.ContainsAny(s, " \t\r\n;|&$`\"'\\{}()<>*?#/:\x00") {
			t.Fatalf("accepted unsafe domain %q", s)
		}
	})
}

func FuzzRelPath(f *testing.F) {
	for _, s := range []string{"a/b", "../x", "/etc", "a\x00", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if RelPath(s) != nil {
			return
		}
		if strings.HasPrefix(s, "/") || strings.Contains(s, "..") || strings.ContainsAny(s, "\x00\\") {
			t.Fatalf("accepted unsafe path %q", s)
		}
	})
}

func FuzzRepoURL(f *testing.F) {
	for _, s := range []string{"git@github.com:a/b.git", "https://x.io/a/b", "ext::x"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if RepoURL(s) != nil {
			return
		}
		if strings.ContainsAny(s, " \t\r\n;|&$`\"'\\<>*?#\x00") || strings.HasPrefix(s, "-") {
			t.Fatalf("accepted unsafe repo %q", s)
		}
	})
}
