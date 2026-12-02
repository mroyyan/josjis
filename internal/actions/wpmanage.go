package actions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"strconv"
	"strings"
	"time"

	"josjis/internal/validate"
)

// What the panel does to a WordPress site from outside, through WP-CLI run as
// the site's own user: read its state, change plugins, themes and a few
// settings, reset a password, and open one-click logins.

const wpInfoCode = `echo json_encode(["version"=>get_bloginfo("version"),"url"=>home_url(),"title"=>get_option("blogname"),"indexing"=>(bool)get_option("blog_public"),"maintenance"=>file_exists(ABSPATH.".maintenance"),"php"=>PHP_VERSION,"locale"=>get_locale(),"theme"=>get_stylesheet(),"multisite"=>is_multisite()]);`

// wpLogin is the mu-plugin behind one-click logins. It accepts one link, once,
// for two minutes, and only if the stored hash matches the token in the link.
const wpLoginPlugin = `<?php
/* Plugin Name: JosJis one-click login */
add_action('init', function () {
	if (empty($_GET['josjis_login']) || !is_string($_GET['josjis_login'])) {
		return;
	}
	$v = get_option('josjis_login');
	delete_option('josjis_login');
	$p = is_string($v) ? explode(':', $v) : array();
	if (count($p) !== 3 || time() > (int) $p[1] || !hash_equals($p[0], hash('sha256', $_GET['josjis_login']))) {
		wp_die('This login link is not valid any more.', '', array('response' => 403));
	}
	$u = get_user_by('id', (int) $p[2]);
	if (!$u) {
		wp_die('This login link is not valid any more.', '', array('response' => 403));
	}
	wp_set_auth_cookie($u->ID, false, is_ssl());
	wp_safe_redirect(admin_url());
	exit;
});
`

// wpCurrent finds the site, checks WordPress is in it and WP-CLI is ready.
func wpCurrent(ctx context.Context, env *Env, domain string) (Site, error) {
	s, err := wordPressSite(env, domain)
	if err != nil {
		return s, err
	}
	if _, ok := installedPackages(ctx, env)["php-cli"]; !ok {
		return s, invalid("install PHP-FPM from Components first (it brings the command line PHP)")
	}
	if err := ensureWPCLI(ctx, env); err != nil {
		return s, err
	}
	return s, nil
}

func wpJSON(out []byte) (json.RawMessage, error) {
	b := []byte(strings.TrimSpace(string(out)))
	if !json.Valid(b) || len(b) > 512*1024 {
		return nil, &Error{Code: CodeFailed, Message: "WordPress did not answer as expected"}
	}
	return json.RawMessage(b), nil
}

func wpFail(prefix string, out []byte) error {
	m := prefix
	if l := oneLine(out); l != "" {
		m += ": " + strings.TrimPrefix(l, "Error: ")
	}
	return &Error{Code: CodeFailed, Message: m}
}

// WPRead returns the state of a WordPress site.
var WPRead = &Def{
	Name: "wp.read", MinRole: RoleOperator, Timeout: 90 * time.Second, Target: wpTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p struct {
			Domain string `json:"domain"`
			What   string `json:"what"`
		}
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		// A PHP site without WordPress is a normal answer, not an error.
		sitesMu.Lock()
		list, lerr := loadSites(env)
		sitesMu.Unlock()
		if lerr != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be read"}
		}
		isPHP := false
		for _, s := range list {
			if s.Domain == p.Domain && s.Kind == "php" {
				isPHP = true
			}
		}
		if !isPHP {
			return nil, invalid("no such PHP site")
		}
		if !env.Files.Exists(webRoot + "/" + p.Domain + "/public/wp-config.php") {
			return map[string]any{"installed": false}, nil
		}
		var args []string
		network := false
		switch p.What {
		case "info":
			args = []string{"eval", wpInfoCode}
		case "plugins":
			args = []string{"plugin", "list", "--fields=name,title,status,update,version", "--format=json"}
		case "themes":
			args = []string{"theme", "list", "--fields=name,title,status,update,version", "--format=json"}
		case "users":
			args = []string{"user", "list", "--fields=ID,user_login,user_email,roles", "--format=json"}
		case "updates":
			args = []string{"core", "check-update", "--format=json"}
			network = true
		default:
			return nil, invalid("unknown request")
		}
		if _, err := wpCurrent(ctx, env, p.Domain); err != nil {
			return nil, err
		}
		out, err := runWPCLI(ctx, env, p.Domain, "", network, args...)
		if err != nil {
			if p.What == "updates" {
				return map[string]any{"installed": true, "data": json.RawMessage("[]"), "unknown": true}, nil
			}
			return nil, wpFail("WordPress could not be read", out)
		}
		if p.What == "updates" && strings.TrimSpace(string(out)) == "" {
			out = []byte("[]")
		}
		data, err := wpJSON(out)
		if err != nil {
			return nil, err
		}
		return map[string]any{"installed": true, "data": data, "code_readonly": env.Files.Exists(webRoot + "/" + p.Domain + "/public/" + readOnlyMarker)}, nil
	},
}

type wpChangeParams struct {
	Domain   string `json:"domain"`
	Op       string `json:"op"`
	Slug     string `json:"slug"`
	UserID   int    `json:"user_id"`
	On       bool   `json:"on"`
	Password string `json:"password"`
}

func (p wpChangeParams) command() (args []string, network, writesCode bool, err error) {
	bad := func(m string) ([]string, bool, bool, error) { return nil, false, false, invalid("%s", m) }
	if p.Op != "user-password" && p.Password != "" {
		return bad("unexpected field")
	}
	switch p.Op {
	case "plugin-activate", "plugin-deactivate", "plugin-update", "plugin-delete", "plugin-install",
		"theme-activate", "theme-update", "theme-delete", "theme-install":
		if !slugRe.MatchString(p.Slug) || p.UserID != 0 || p.On {
			return bad("the plugin or theme name is not valid")
		}
		kind, verb, _ := strings.Cut(p.Op, "-")
		args = []string{kind, verb, p.Slug}
		network = verb == "update" || verb == "install"
		writesCode = verb == "update" || verb == "install" || verb == "delete"
		return args, network, writesCode, nil
	case "plugin-update-all", "theme-update-all":
		if p.Slug != "" || p.UserID != 0 || p.On {
			return bad("unexpected field")
		}
		kind, _, _ := strings.Cut(p.Op, "-")
		return []string{kind, "update", "--all"}, true, true, nil
	case "setting-maintenance", "setting-indexing":
		if p.Slug != "" || p.UserID != 0 {
			return bad("unexpected field")
		}
		if p.Op == "setting-maintenance" {
			if p.On {
				return []string{"maintenance-mode", "activate"}, false, false, nil
			}
			return []string{"maintenance-mode", "deactivate"}, false, false, nil
		}
		v := "0"
		if p.On {
			v = "1"
		}
		return []string{"option", "update", "blog_public", v}, false, false, nil
	case "user-password":
		if p.Slug != "" || p.On || p.UserID < 1 || len(p.Password) < 12 || len(p.Password) > 128 || strings.ContainsAny(p.Password, "\x00\r\n") {
			return bad("check the user and the password (12 to 128 characters)")
		}
		return []string{"user", "update", strconv.Itoa(p.UserID), "--prompt=user_pass"}, false, false, nil
	}
	return bad("unknown operation")
}

// WPChange changes plugins, themes and settings of a WordPress site.
var WPChange = &Def{
	Name: "wp.change", MinRole: RoleAdmin, Sensitive: true, Timeout: 10 * time.Minute, Target: wpTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p wpChangeParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		args, network, writesCode, err := p.command()
		if err != nil {
			return nil, err
		}
		if _, err := wordPressSite(env, p.Domain); err != nil {
			return nil, err
		}
		if writesCode && env.Files.Exists(webRoot+"/"+p.Domain+"/public/"+readOnlyMarker) {
			return nil, invalid("the code of this site is read-only; make it writable in Protection first")
		}
		if _, err := wpCurrent(ctx, env, p.Domain); err != nil {
			return nil, err
		}
		stdin := ""
		if p.Op == "user-password" {
			stdin = p.Password + "\n"
		}
		out, err := runWPCLI(ctx, env, p.Domain, stdin, network, args...)
		out = redact(out, p.Password)
		if err != nil {
			return nil, wpFail("WordPress refused it", out)
		}
		if p.Op == "user-password" {
			// WP-CLI repeats the command it read from the prompt, password included.
			out = []byte("password changed")
		}
		return map[string]string{"domain": p.Domain, "op": p.Op, "result": oneLine(out)}, nil
	},
}

// WPLogin prepares a one-time login link for a user of a WordPress site. The
// token is returned once and stored nowhere but as a hash in the site's own
// database, where it lives for two minutes.
var WPLogin = &Def{
	Name: "wp.login", MinRole: RoleAdmin, Sensitive: true, Timeout: 90 * time.Second, Target: wpTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p struct {
			Domain string `json:"domain"`
			UserID int    `json:"user_id"`
		}
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil || p.UserID < 1 {
			return nil, invalid("check the domain and the user")
		}
		if _, err := wpCurrent(ctx, env, p.Domain); err != nil {
			return nil, err
		}
		if err := installLoginHelper(env, p.Domain); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the login helper could not be put in place"}
		}
		if out, err := runWPCLI(ctx, env, p.Domain, "", false, "user", "get", strconv.Itoa(p.UserID), "--field=ID"); err != nil {
			return nil, wpFail("that user was not found", out)
		}
		token, err := randomSecret(40)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "could not create a secret"}
		}
		sum := sha256.Sum256([]byte(token))
		now := time.Now()
		if env.Now != nil {
			now = env.Now()
		}
		value := hex.EncodeToString(sum[:]) + ":" + strconv.FormatInt(now.Add(2*time.Minute).Unix(), 10) + ":" + strconv.Itoa(p.UserID)
		if out, err := runWPCLI(ctx, env, p.Domain, "", false, "option", "update", "josjis_login", value); err != nil {
			return nil, wpFail("the login link could not be prepared", out)
		}
		return map[string]any{"token": token, "expires_in": 120}, nil
	},
}

// installLoginHelper puts the one-time login plugin in place as root. The site's
// own user owns wp-content, so every step goes through a handle that cannot
// leave the site's public folder, even if a plugin replaced a folder with a
// link to somewhere else (/etc, say).
func installLoginHelper(env *Env, domain string) error {
	root, err := env.siteFiles().OpenRoot(webRoot + "/" + domain + "/public")
	if err != nil {
		return err
	}
	defer root.Close()
	for _, d := range []string{"wp-content/mu-plugins"} {
		if err := root.Mkdir(d, 0, 0, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	const file = "wp-content/mu-plugins/josjis-login.php"
	if cur, _, err := root.Read(file, 1<<16); err == nil && string(cur) == wpLoginPlugin {
		return nil
	}
	return root.Write(file, []byte(wpLoginPlugin), 0, 0, 0o644, true)
}
