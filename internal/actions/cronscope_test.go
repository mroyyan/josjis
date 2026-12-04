package actions

import (
	"context"
	"strings"
	"testing"
)

// A caller that names the site cannot reach another site's task by its id.
func TestATaskActionThatNamesASiteMustMatchTheTasksSite(t *testing.T) {
	e, fs, _ := cronJobEnv(t)
	res, err := cronSave(e, phpJob)
	if err != nil {
		t.Fatal(err)
	}
	id := res.(map[string]any)["id"].(string)
	ctx := context.Background()
	wrong := `{"id":"` + id + `","domain":"shop.example.com"}`
	for name, d := range map[string]*Def{"run": CronRun, "log": CronLog, "delete": CronDelete} {
		if _, err := d.Run(ctx, e, []byte(wrong)); err == nil || !strings.Contains(err.Error(), "no such task") {
			t.Errorf("cron.%s accepted a task of another site: %v", name, err)
		}
	}
	if _, err := CronRun.Run(ctx, e, []byte(`{"id":"`+id+`","domain":"not a domain"}`)); err == nil {
		t.Error("an invalid domain was accepted")
	}
	if len(loadJobs(e)) != 1 {
		t.Fatal("the task was deleted by a call for another site")
	}
	right := `{"id":"` + id + `","domain":"blog.example.com"}`
	for name, d := range map[string]*Def{"run": CronRun, "log": CronLog} {
		if _, err := d.Run(ctx, e, []byte(right)); err != nil {
			t.Errorf("cron.%s with the right site: %v", name, err)
		}
	}
	// Without a domain they keep working (the panel does not pass one yet).
	if _, err := CronRun.Run(ctx, e, []byte(`{"id":"`+id+`"}`)); err != nil {
		t.Errorf("cron.run without a domain: %v", err)
	}
	if _, err := CronDelete.Run(ctx, e, []byte(right)); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files[unitsDir+"/josjis-job-"+id+".timer"]; ok || len(loadJobs(e)) != 0 {
		t.Error("the task was not removed")
	}
}
