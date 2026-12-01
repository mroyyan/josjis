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

// dailyBackups backs up all sites and every database the panel created, once a
// day. It acts as the "scheduler" user with the operator role: enough to make
// backups, nothing more.
func dailyBackups(ctx context.Context, c *agentclient.Client, log *slog.Logger, notify func(event, subject, text string), hh, mm int) {
	actor := wire.Actor{User: "scheduler", Role: "operator", IP: ""}
	for {
		wait := time.Until(nextRun(time.Now(), hh, mm))
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		run := func(params map[string]string) {
			cctx, cancel := context.WithTimeout(ctx, 40*time.Minute)
			defer cancel()
			if _, err := c.Do(cctx, "backup.create", params, actor, 0); err != nil {
				log.Warn("scheduled backup failed", "scope", params["scope"], "name", params["name"], "err", err)
				notify("backup.failed", params["scope"]+":"+params["name"], "The scheduled backup of "+params["scope"]+" "+params["name"]+" failed.")
			}
		}
		run(map[string]string{"scope": "sites"})
		lctx, cancel := context.WithTimeout(ctx, time.Minute)
		res, err := c.Do(lctx, "db.list", nil, actor, 0)
		cancel()
		if err != nil {
			log.Warn("scheduled backup: cannot list databases", "err", err)
			notify("backup.failed", "db-list", "The scheduled backup could not list the databases.")
			continue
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
}
