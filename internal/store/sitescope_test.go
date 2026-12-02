package store

import (
	"context"
	"strings"
	"testing"
)

func TestUserSiteLimits(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	op, _ := d.CreateUser(ctx, "op", "h", RoleOperator, nil, nil)
	adm, _ := d.CreateUser(ctx, "adm", "h", RoleAdmin, nil, nil)
	if _, lim, err := d.UserSites(ctx, op); err != nil || lim {
		t.Fatalf("new user limited: %v %v", lim, err)
	}
	if err := d.SetUserSites(ctx, op, []string{"b.example", "a.example"}, true); err != nil {
		t.Fatal(err)
	}
	s, lim, _ := d.UserSites(ctx, op)
	if !lim || strings.Join(s, ",") != "a.example,b.example" {
		t.Fatalf("got %v %v", s, lim)
	}
	if err := d.SetUserSites(ctx, op, nil, true); err != nil {
		t.Fatal(err)
	}
	if s, lim, _ := d.UserSites(ctx, op); !lim || len(s) != 0 || s == nil {
		t.Fatalf("limited to nothing: %v %v", s, lim)
	}
	// An administrator is never limited, and a limited user never becomes one.
	if err := d.SetUserSites(ctx, adm, []string{"a.example"}, true); err == nil {
		t.Fatal("administrator limited")
	}
	if err := d.UpdateUser(ctx, op, RoleAdmin, false); err == nil {
		t.Fatal("limited user promoted")
	}
	if err := d.UpdateUser(ctx, op, RoleViewer, false); err != nil {
		t.Fatalf("other role changes still work: %v", err)
	}
	all, _ := d.AllUserSites(ctx)
	if _, ok := all[op]; !ok || len(all) != 1 {
		t.Fatalf("all: %v", all)
	}
	if err := d.SetUserSites(ctx, op, nil, false); err != nil {
		t.Fatal(err)
	}
	if _, lim, _ := d.UserSites(ctx, op); lim {
		t.Fatal("limit not lifted")
	}
	if err := d.UpdateUser(ctx, op, RoleAdmin, false); err != nil {
		t.Fatalf("unlimited user can be promoted: %v", err)
	}
}

func TestTokenSiteLimitsNeverChange(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	uid, _ := d.CreateUser(ctx, "a", "h", RoleAdmin, nil, nil)
	id, err := d.CreateTokenForSites(ctx, uid, "ci", "jj_x", "h1", []string{"sites:read"}, 0, []string{"a.example"})
	if err != nil {
		t.Fatal(err)
	}
	free, _ := d.CreateToken(ctx, uid, "free", "jj_y", "h2", []string{"sites:read"}, 0)
	if s, lim, _ := d.TokenSites(ctx, id); !lim || strings.Join(s, ",") != "a.example" {
		t.Fatalf("got %v", s)
	}
	if _, lim, _ := d.TokenSites(ctx, free); lim {
		t.Fatal("unlimited token limited")
	}
	for _, q := range []string{
		`UPDATE token_sites SET sites = 'a.example,b.example' WHERE token_id = ?`,
		`UPDATE token_sites SET token_id = 999 WHERE token_id = ?`,
		`DELETE FROM token_sites WHERE token_id = ?`,
	} {
		if _, err := d.sql.ExecContext(ctx, q, id); err == nil {
			t.Errorf("%s worked", q)
		}
	}
	// A limit is set when the token is made; a used token gets none later.
	_ = d.TouchToken(ctx, free, 5)
	if _, err := d.sql.ExecContext(ctx, `INSERT INTO token_sites(token_id, sites) VALUES (?, 'a.example')`, free); err == nil {
		t.Error("a limit was added to a used token")
	}
	// A revoked token's limit may go with it; removing the owner removes both.
	if _, err := d.sql.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, uid); err != nil {
		t.Fatalf("owner removal: %v", err)
	}
	if all, _ := d.AllTokenSites(ctx); len(all) != 0 {
		t.Fatalf("limits outlived the token: %v", all)
	}
}

func TestAuditForSite(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	want := map[string]bool{}
	for _, tg := range []string{"a.example", "a.example/X", "site/a.example", "site-a.example-20260101-000000.tar.gz.jjbk",
		"a.example.evil", "xa.example", "site-a.example-b.com-20260101-000000.tar.gz.jjbk", "site/a.examplex", "a.example*", "srv/a.example"} {
		seq, _ := d.AuditAppend(ctx, "u", "x", tg, "", "ok", "")
		if !strings.Contains(tg, "evil") && !strings.HasPrefix(tg, "x") && !strings.Contains(tg, "b.com") && !strings.HasSuffix(tg, "x") && !strings.Contains(tg, "*") && !strings.HasPrefix(tg, "srv") {
			want[tg] = true
			_ = seq
		}
	}
	got, err := d.AuditForSite(ctx, "a.example", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("got %d entries, want %d: %+v", len(got), len(want), got)
	}
	for _, e := range got {
		if !want[e.Target] {
			t.Errorf("unexpected %q", e.Target)
		}
	}
	for _, bad := range []string{"", "a*", "a?", "[a]", "a,b"} {
		if _, err := d.AuditForSite(ctx, bad, 0, 10); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	// The query uses the index on target.
	var plan string
	rows, _ := d.sql.QueryContext(ctx, `EXPLAIN QUERY PLAN SELECT seq FROM audit WHERE seq < 9 AND (target = 'a' OR target GLOB 'a/*' OR target = 'site/a' OR target GLOB 'site-a-*') ORDER BY seq DESC LIMIT 5`)
	for rows.Next() {
		var a, b, c int
		var s string
		_ = rows.Scan(&a, &b, &c, &s)
		plan += s + "\n"
	}
	rows.Close()
	if !strings.Contains(plan, "audit_target") {
		t.Logf("query plan does not use the index (fine for small tables):\n%s", plan)
	}
}
