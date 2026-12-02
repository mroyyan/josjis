package web

import (
	"context"
	"testing"
)

func TestARemovedSiteIsForgottenByUserLimitsAndScans(t *testing.T) {
	f := setup(t, false)
	ctx := context.Background()
	u, err := f.db.UserByName(ctx, "ops")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.SetUserSites(ctx, u.ID, []string{"a.example.com", "gone.example.com"}, true); err != nil {
		t.Fatal(err)
	}
	f.s.saveScanMap(ctx, scanScheduleKey, map[string]ScanPlan{"gone.example.com": {Enabled: true}, "a.example.com": {Enabled: true}})
	f.s.forgetSite(ctx, "gone.example.com")
	sites, limited, _ := f.db.UserSites(ctx, u.ID)
	if !limited || len(sites) != 1 || sites[0] != "a.example.com" {
		t.Errorf("limit after removal: %v limited=%v", sites, limited)
	}
	plans := f.s.scanPlans(ctx)
	if _, ok := plans["gone.example.com"]; ok || len(plans) != 1 {
		t.Errorf("scan plans: %v", plans)
	}
}
