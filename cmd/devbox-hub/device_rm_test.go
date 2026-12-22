package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/hub/meta"
)

func TestDeviceRmAcceptsIDPrefix(t *testing.T) {
	data := t.TempDir()
	db, err := meta.Open(filepath.Join(data, "devbox-hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"aaaaaaaaaaaa1111", "aaaaaaaaaaaa2222", "bbbbbbbbbbbb3333"} {
		if err := db.AddDevice(id, id, []byte("pub"), 1); err != nil {
			t.Fatal(err)
		}
		if err := db.Revoke(id); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	run := func(arg string) (string, error) {
		cmd := deviceCmd()
		rm, _, err := cmd.Find([]string{"rm"})
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		rm.SetOut(&buf)
		_ = rm.Flags().Set("data", data)
		err = rm.RunE(rm, []string{arg})
		return buf.String(), err
	}
	if _, err := run("aaaaaaaaaaaa"); err == nil || !strings.Contains(err.Error(), "ambiguous") || !strings.Contains(err.Error(), "aaaaaaaaaaaa1111") || !strings.Contains(err.Error(), "aaaaaaaaaaaa2222") {
		t.Fatalf("ambiguous prefix: %v", err)
	}
	if out, err := run("bbbbbbbbbbbb"); err != nil || !strings.Contains(out, "bbbbbbbbbbbb3333") {
		t.Fatalf("prefix rm: %q %v", out, err)
	}
	for _, short := range []string{"a", "aaaaaaa"} { // under 8 characters is not a prefix match
		if _, err := run(short); err == nil || !strings.Contains(err.Error(), "no such device") {
			t.Fatalf("%q: %v", short, err)
		}
	}
	if _, err := run("zzzz"); err == nil || !strings.Contains(err.Error(), "no such device") {
		t.Fatalf("unknown: %v", err)
	}
	if _, err := run("aaaaaaaaaaaa1111"); err != nil {
		t.Fatalf("exact id: %v", err)
	}
}
