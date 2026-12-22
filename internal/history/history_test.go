package history

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/manifest"
)

func store(t *testing.T) (map[string][]byte, *Reader, func(...manifest.Entry) string) {
	blobs := map[string][]byte{}
	r := NewReader(func(h string) ([]byte, error) {
		b, ok := blobs[h]
		if !ok {
			return nil, fmt.Errorf("missing: %w", ErrPruned)
		}
		return b, nil
	})
	put := func(es ...manifest.Entry) string {
		m := manifest.Manifest{Entries: es}
		b, err := m.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		blobs[m.ID()] = b
		return m.ID()
	}
	return blobs, r, put
}

func TestPathLogDeletionAndPruned(t *testing.T) {
	blobs, r, put := store(t)
	a := manifest.Entry{Path: "a", Size: 1}
	f := manifest.Entry{Path: "dir/f", Size: 2, Chunks: []string{"1"}}
	f2 := manifest.Entry{Path: "dir/f", Size: 3, Chunks: []string{"2"}}
	s1, s2, s3, s4 := put(a), put(a, f), put(a, f2), put(a, manifest.Entry{Path: "z"})
	snaps := []Snapshot{{ID: s4, Parent: s3}, {ID: s3, Parent: s2}, {ID: s2, Parent: s1}, {ID: s1}}
	ev, holds, pruned, err := r.PathLog(snaps, "dir", "f")
	if err != nil || pruned != 0 || holds != s3 || len(ev) != 3 {
		t.Fatalf("%v %v %v %+v", err, pruned, holds, ev)
	}
	if ev[0].Change != Deleted || ev[0].Restore != s3 || ev[0].Size != 3 || ev[1].Change != Modified || ev[2].Change != Added || ev[2].Restore != s2 {
		t.Fatalf("events %+v", ev)
	}
	delete(blobs, s1)
	r = NewReader(r.get)
	ev, _, pruned, err = r.PathLog(snaps, "", "dir/f")
	if err != nil || pruned != 1 || ev[len(ev)-1].Change != Present {
		t.Fatalf("pruned: %v %d %+v", err, pruned, ev)
	}
	if _, err := r.Manifest(s1); !errors.Is(err, ErrPruned) {
		t.Fatalf("want pruned, got %v", err)
	}
}

func TestIntegrityAndResolve(t *testing.T) {
	blobs, r, put := store(t)
	id := put(manifest.Entry{Path: "a"})
	blobs[id] = []byte(`{"Entries":[]}`)
	if _, err := r.Manifest(id); err == nil {
		t.Fatal("tampered manifest accepted")
	}
	ids := []string{"aaaaaaaa11", "aaaaaaaa22", "bbbbbbbb33", "bbbbbbbb33"}
	if got, err := Resolve(ids, "bbbbbbbb"); err != nil || got != "bbbbbbbb33" {
		t.Fatal(got, err)
	}
	var amb *AmbiguousError
	if _, err := Resolve(ids, "aaaaaaaa"); !errors.As(err, &amb) || len(amb.Candidates) != 2 {
		t.Fatal(err)
	}
	if _, err := Resolve(ids, "aaaa"); !errors.Is(err, ErrBadID) {
		t.Fatal(err)
	}
	if _, err := Resolve(ids, "cccccccc"); !errors.Is(err, ErrNoMatch) {
		t.Fatal(err)
	}
}

// The diff must round-trip through a real patch tool.
func TestUnifiedApplies(t *testing.T) {
	patch, err := exec.LookPath("patch")
	if err != nil {
		t.Skip("no patch tool")
	}
	var long []string
	for i := range 40 {
		long = append(long, fmt.Sprintf("line %d\n", i))
	}
	base := strings.Join(long, "")
	for name, c := range map[string][2]string{
		"two hunks":    {base, strings.Replace(strings.Replace(base, "line 2\n", "two\n", 1), "line 35\n", "", 1)},
		"no newline":   {"a\nb", "a\nc"},
		"add newline":  {"a", "a\n"},
		"from empty":   {"", "a\nb\n"},
		"to empty":     {"a\nb\n", ""},
		"insert start": {base, "new\n" + base},
		"near hunks":   {base, strings.Replace(strings.Replace(base, "line 10\n", "x\n", 1), "line 17\n", "y\n", 1)},
	} {
		d, ok := Unified("old", "new", []byte(c[0]), []byte(c[1]))
		if !ok || d == "" {
			t.Fatalf("%s: no diff", name)
		}
		file := filepath.Join(t.TempDir(), "f")
		if err := os.WriteFile(file, []byte(c[0]), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(patch, "-s", file)
		cmd.Stdin = strings.NewReader(d)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s\n%s", name, err, out, d)
		}
		got, err := os.ReadFile(file)
		if os.IsNotExist(err) {
			got, err = nil, nil
		}
		if err != nil || string(got) != c[1] {
			t.Fatalf("%s: got %q\n%s", name, got, d)
		}
	}
	if d, _ := Unified("a", "b", []byte("x"), []byte("x")); d != "" {
		t.Fatal("diff of equal content")
	}
	if !IsBinary([]byte{0, 1}) || IsBinary([]byte("ok")) {
		t.Fatal("binary detection")
	}
}
