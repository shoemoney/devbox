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
assert.equal(verText(""),"Version not reported (2.6.3 or older)");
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
assert.equal(deletedSource("93f5c9d3","09:56 PM",true),"snapshot 93f5c9d3, from just before the file was deleted at 09:56 PM");
assert.equal(deletedSource("93f5c9d3","Dec 20 08:43 PM",false),"snapshot 93f5c9d3, from just before the file was deleted on Dec 20 08:43 PM");
assert.equal(deletedSource("93f5c9d3","",false),"snapshot 93f5c9d3, from just before the file was deleted");
assert.equal(shownSubpath({subpath:"docs",message:"cannot sync work/docs: nope"},false),"docs");
assert.equal(shownSubpath({subpath:"docs",message:"cannot sync work: permission denied (file names hidden)"},false),"");
assert.equal(shownSubpath({subpath:"docs",message:"x"},true),"");
assert.equal(shownMessage({kind:"mount",share:"work",subpath:"docs",message:"cannot sync work/docs: permission denied (file names hidden)"},false),"cannot sync work: permission denied (file names hidden)");
// whatever a path holds, the shell must get it back as one literal argument
const run=require("child_process").execFileSync;
for(const v of ["plain/a.txt","with space.md","it's","say \"hi\"","$(touch pwned)","a\x60id\x60b","x;y|z&w","~/x","*?[a]","-n","<file>",""])
  assert.equal(run("sh",["-c","printf %s "+shq(v)]).toString(),v);
for(const v of ["a\nb","a\rb","a\tb","a\u001b[2J","a\u007f","a\u0085b"]) assert.equal(shq(v),null);
assert.equal(logCmd("proj","my file"),"devbox log proj --path 'my file'");
assert.equal(logCmd("proj",""),"devbox log proj --files");
assert.equal(logCmd("proj","a\nb"),null);
// newest first: n was pushed after the share was restored back to a, so b and c are on a dead branch
const es=[{id:"n",parent:"a"},{id:"c",parent:"b"},{id:"b",parent:"a"},{id:"a",parent:"z"},{id:"z",parent:""}];
assert.deepEqual(sinceTarget(es,"c","a"),["c","b"]);
assert.deepEqual(sinceTarget(es,"n","z"),["n","a"]);
assert.deepEqual(sinceTarget(es,"n","n"),[]);
assert.equal(sinceTarget(es,"n","b"),null);
assert.equal(sinceTarget(es,"a","c"),null);
assert.equal(sinceTarget(es,"n","missing"),null);
`
	f := filepath.Join(t.TempDir(), "v27.js")
	if err := os.WriteFile(f, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, f).CombinedOutput(); err != nil {
		t.Fatalf("wording rules failed:\n%s", out)
	}
}
