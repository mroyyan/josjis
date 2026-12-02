package actions

import (
	"context"
	"strings"
	"testing"
)

func TestInstallingASecondWebServerKeepsTheOneThatServesTheSites(t *testing.T) {
	// Only nginx is installed: it is remembered as the choice.
	e, fs, r := wsEnv("", "nginx ii  1\n")
	e.WebServer = ""
	ws, err := activeServer(context.Background(), e)
	if err != nil || ws.ID() != "nginx" {
		t.Fatalf("%v %v", ws, err)
	}
	if !strings.Contains(string(fs.files[webServerChoice]), "nginx") {
		t.Error("the only server was not remembered")
	}
	// Apache is installed later: the choice stays.
	r.dpkg = "nginx ii  1\napache2 ii  2\n"
	if ws, err := activeServer(context.Background(), e); err != nil || ws.ID() != "nginx" {
		t.Fatalf("after installing apache: %v %v", ws, err)
	}
	// An install from before the choice was remembered: no choice file, two servers, sites on nginx only.
	delete(fs.files, webServerChoice)
	fs.files[nginxDir+"/josjis-a.example.com.conf"] = []byte("x")
	ws, err = activeServer(context.Background(), e)
	if err != nil || ws.ID() != "nginx" {
		t.Fatalf("an existing install with sites on nginx: %v %v", ws, err)
	}
	// Two servers and sites on both, or on neither: the person has to choose.
	delete(fs.files, webServerChoice)
	fs.files[apacheDir+"/josjis-b.example.com.conf"] = []byte("x")
	if _, err := activeServer(context.Background(), e); err == nil {
		t.Error("sites on two servers: it must ask")
	}
	delete(fs.files, nginxDir+"/josjis-a.example.com.conf")
	delete(fs.files, apacheDir+"/josjis-b.example.com.conf")
	delete(fs.files, webServerChoice)
	if _, err := activeServer(context.Background(), e); err == nil {
		t.Error("two servers and no sites: it must ask")
	}
}
