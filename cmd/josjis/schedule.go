package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"josjis/internal/agentclient"
	"josjis/internal/wire"
)

// parseClock reads "HH:MM".
func parseClock(s string) (int, int, error) {
	var h, m int
	if n, err := fmt.Sscanf(s, "%d:%d", &h, &m); err != nil || n != 2 || h < 0 || h > 23 || m < 0 || m > 59 || len(s) != 5 {
		return 0, 0, errors.New("use the form HH:MM, for example 03:00")
	}
	return h, m, nil
}

// nextRun is the next time the clock reads hh:mm after now.
func nextRun(now time.Time, hh, mm int) time.Time {
	t := time.Date(now.Year(), now.Month(), now.Day(), hh, mm, 0, 0, now.Location())
	if !t.After(now) {
		t = t.AddDate(0, 0, 1)
	}
	return t
}

// backupPlan is when the daily backup runs; enabled is false when it is off.
type backupPlan struct {
	enabled bool
	hh, mm  int
}

// dailyBackups backs up all sites and every database the panel created, once a
// day, at the time the plan gives (it is read again every half minute, so a
// change on the Backups page takes effect at once). It acts as the "scheduler"
// user with the operator role: enough to make backups and copy them to the
// remote storage, nothing more.
func dailyBackups(ctx context.Context, c *agentclient.Client, log *slog.Logger, notify func(event, subject, text string), plan func() backupPlan) {
	actor := wire.Actor{User: "scheduler", Role: "operator", IP: ""}
	lastDay := ""
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		p := plan()
		now := time.Now()
		day := now.Format("2006-01-02")
		if !p.enabled || now.Hour() != p.hh || now.Minute() != p.mm || day == lastDay {
			continue
		}
		lastDay = day
		runDailyBackups(ctx, c, log, notify, actor)
	}
}

func runDailyBackups(ctx context.Context, c *agentclient.Client, log *slog.Logger, notify func(event, subject, text string), actor wire.Actor) {
	remote := false
	{
		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		res, err := c.Do(rctx, "remote.get", nil, actor, 0)
		cancel()
		var r struct {
			Configured bool `json:"configured"`
			Enabled    bool `json:"enabled"`
		}
		if err == nil && json.Unmarshal(res, &r) == nil {
			remote = r.Configured && r.Enabled
		}
	}
	run := func(params map[string]string) {
		cctx, cancel := context.WithTimeout(ctx, 40*time.Minute)
		res, err := c.Do(cctx, "backup.create", params, actor, 0)
		cancel()
		if err != nil {
			log.Warn("scheduled backup failed", "scope", params["scope"], "name", params["name"], "err", err)
			notify("backup.failed", params["scope"]+":"+params["name"], "The scheduled backup of "+params["scope"]+" "+params["name"]+" failed.")
			return
		}
		if !remote {
			return
		}
		var made struct {
			File string `json:"file"`
		}
		if json.Unmarshal(res, &made) != nil || made.File == "" {
			return
		}
		pctx, pcancel := context.WithTimeout(ctx, 62*time.Minute)
		defer pcancel()
		if _, err := c.Do(pctx, "remote.push", map[string]string{"file": made.File}, actor, 0); err != nil {
			log.Warn("copy to remote storage failed", "file", made.File, "err", err)
			notify("backup.failed", made.File, "The backup "+made.File+" was made, but copying it to the remote storage failed: "+err.Error())
		}
	}
	run(map[string]string{"scope": "sites"})
	lctx, cancel := context.WithTimeout(ctx, time.Minute)
	res, err := c.Do(lctx, "db.list", nil, actor, 0)
	cancel()
	if err != nil {
		log.Warn("scheduled backup: cannot list databases", "err", err)
		notify("backup.failed", "db-list", "The scheduled backup could not list the databases.")
		return
	}
	var out struct {
		Databases []struct{ Engine, Name string } `json:"databases"`
	}
	if json.Unmarshal(res, &out) == nil {
		for _, d := range out.Databases {
			run(map[string]string{"scope": "database", "engine": d.Engine, "name": d.Name})
		}
	}
}
