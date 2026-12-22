package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
)

// The history, version and alert screens keep their wording rules in one marked
// block of pure functions, so node can check them without a browser.
func TestDashboardV27Wording(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	page, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`(?s)/\*v27-pure-start\*/(.*?)/\*v27-pure-end\*/`).FindSubmatch(page)
	if block == nil {
		t.Fatal("index.html has no v27-pure block")
	}
	script := `"use strict";const assert=require("assert");` + string(block[1]) + `
assert.equal(verText(""),"2.6.3 or older");
assert.equal(verText("v2.7.0"),"v2.7.0");
assert.equal(platformText("linux","arm64"),"linux / arm64");
assert.equal(platformText("",""),"not reported");
assert.equal(countsText({added:2,modified:1,deleted:0}),"2 added · 1 changed");
assert.equal(countsText({added:0,modified:0,deleted:0}),"no file changes");
assert.equal(alertText({kind:"offline",device_name:"laptop",message:"has been offline"}),"laptop has been offline");
assert.equal(alertText({kind:"hub-disk",device_name:"",message:"the hub's data disk is low"}),"The hub's data disk is low");
assert.equal(openProblems([{id:"a",muted:true},{id:"b",muted:false}]).length,1);
assert.equal(openProblems(null).length,0);
assert.equal(endText({recovered:true}),"Recovered");
assert.equal(endText({recovered:false}),"Ended, no longer reported");
assert.equal(endText({}),"Ended");
`
	f := filepath.Join(t.TempDir(), "v27.js")
	if err := os.WriteFile(f, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, f).CombinedOutput(); err != nil {
		t.Fatalf("wording rules failed:\n%s", out)
	}
}
