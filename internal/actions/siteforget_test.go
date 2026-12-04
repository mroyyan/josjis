package actions

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// A site that is removed and added again under the same name inherits nothing
// the agent kept under that name.
func TestARemovedSiteLeavesNothingForTheNextSiteOfTheSameName(t *testing.T) {
	e, fs, _ := phpEnv(true)
	const d, other = "blog.example.com", "shop.example.com"
	if err := addPHP(t, e, d); err != nil {
		t.Fatal(err)
	}
	if err := addPHP(t, e, other); err != nil {
		t.Fatal(err)
	}
	fs.files[autoDeployPath] = []byte(`{"` + d + `":{"repo":"https://github.com/acme/old.git","ref":"main"},"` + other + `":{"repo":"https://github.com/acme/shop.git","ref":"main"}}`)
	for _, k := range []string{d, d + ".pub", other, other + ".pub"} {
		fs.files[keysDir+"/"+k] = []byte("key")
	}
	fs.files[stageEnvPrev(d)] = []byte("DB_PASSWORD=old")
	fs.files[stageEnvJournal(d)] = []byte("DB_PASSWORD=old")
	fs.files[stageEnvPrev(other)] = []byte("kept")
	fs.files[cronJobsPath] = []byte(`[{"id":"aaaa1111","domain":"` + d + `","name":"x","kind":"php","script":"a.php","schedule":{"every":"hourly"}},{"id":"bbbb2222","domain":"` + other + `","name":"y","kind":"php","script":"b.php","schedule":{"every":"hourly"}}]`)

	if _, err := SiteRemove.Run(context.Background(), e, json.RawMessage(`{"domain":"`+d+`"}`)); err != nil {
		t.Fatal(err)
	}
	var m map[string]AutoDeploy
	if err := json.Unmarshal(fs.files[autoDeployPath], &m); err != nil {
		t.Fatal(err)
	}
	if _, ok := m[d]; ok {
		t.Fatal("the auto-deploy entry of the removed site is still there")
	}
	if _, ok := m[other]; !ok {
		t.Fatal("another site's auto-deploy entry was dropped")
	}
	for _, k := range []string{d, d + ".pub"} {
		if _, ok := fs.files[keysDir+"/"+k]; ok {
			t.Fatalf("the deploy key %s was kept", k)
		}
	}
	for _, k := range []string{other, other + ".pub"} {
		if _, ok := fs.files[keysDir+"/"+k]; !ok {
			t.Fatalf("the deploy key %s of another site was removed", k)
		}
	}
	if _, ok := fs.files[stageEnvPrev(d)]; ok {
		t.Fatal("the saved push environment was kept")
	}
	if _, ok := fs.files[stageEnvJournal(d)]; ok {
		t.Fatal("the push journal was kept")
	}
	if string(fs.files[stageEnvPrev(other)]) != "kept" {
		t.Fatal("another site's saved environment was removed")
	}
	if strings.Contains(string(fs.files[cronJobsPath]), d) || !strings.Contains(string(fs.files[cronJobsPath]), other) {
		t.Fatalf("scheduled tasks: %s", fs.files[cronJobsPath])
	}

	// The same name again: a webhook has nothing to redeploy from.
	if err := addPHP(t, e, d); err != nil {
		t.Fatal(err)
	}
	if _, err := DeployAuto.Run(context.Background(), e, json.RawMessage(`{"domain":"`+d+`"}`)); err == nil || !strings.Contains(err.Error(), "not turned on") {
		t.Fatalf("a new site of the same name inherited auto-deploy: %v", err)
	}
	st, err := DeployAutoStatus.Run(context.Background(), e, json.RawMessage(`{"domain":"`+d+`"}`))
	if err != nil || st.(map[string]any)["enabled"] != false {
		t.Fatalf("%v %v", st, err)
	}
}
