package config

import (
	"fmt"
	"sync"
	"testing"
)

func TestDaemonRoundTrip(t *testing.T) {
	dir := t.TempDir()
	in := Daemon{Hub: "hub.shoemoney.ai", Mounts: []Mount{
		{Share: "projects", Local: "/Users/jh/Projects", Hub: "hub.shoemoney.ai"},
		{Share: "projects", Subpath: "p22/backend", Local: "/var/www", Hub: "hub.shoemoney.ai", ReadOnly: true},
	}}
	if err := SaveDaemon(dir, in); err != nil {
		t.Fatal(err)
	}
	out, err := LoadDaemon(dir)
	if err != nil {
		t.Fatal(err)
	}
	if out.Hub != in.Hub || len(out.Mounts) != 2 {
		t.Fatalf("roundtrip mismatch: %+v", out)
	}
	if !out.Mounts[1].ReadOnly || out.Mounts[1].Subpath != "p22/backend" {
		t.Fatalf("mount fields lost: %+v", out.Mounts[1])
	}
}

func TestLoadDaemonMissingIsEmpty(t *testing.T) {
	d, err := LoadDaemon(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if d.Hub != "" || len(d.Mounts) != 0 {
		t.Fatalf("expected empty daemon for missing file, got %+v", d)
	}
}

func TestStateRoundTrip(t *testing.T) {
	dir := t.TempDir()
	in := map[string]string{"share\x00\x00/local": "snap123"}
	if err := SaveState(dir, in); err != nil {
		t.Fatal(err)
	}
	got, err := LoadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got["share\x00\x00/local"] != "snap123" {
		t.Fatalf("round-trip mismatch: %v", got)
	}
}

func TestUpdateDaemonMergesConcurrently(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, e := UpdateDaemon(dir, func(d *Daemon) { d.Mounts = append(d.Mounts, Mount{Share: fmt.Sprint("s", i), Local: "/x"}) }); e != nil {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	d, _ := LoadDaemon(dir)
	if len(d.Mounts) != 12 {
		t.Fatalf("lost updates: %d of 12", len(d.Mounts))
	}
}

func TestMergeManagedKeepsManualAndOtherFields(t *testing.T) {
	dir := t.TempDir()
	SaveDaemon(dir, Daemon{Hub: "h", Bearer: "b", Mounts: []Mount{{Share: "man", Local: "/m"}, {Share: "old", Local: "/o", Managed: true}}})
	d, e := MergeManaged(dir, []Mount{{Share: "new", Local: "/n", Managed: true}})
	if e != nil || d.Hub != "h" || len(d.Mounts) != 2 || d.Mounts[0].Share != "man" || d.Mounts[1].Share != "new" {
		t.Fatalf("%+v %v", d, e)
	}
}
