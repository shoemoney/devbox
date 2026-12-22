package history

import (
	"testing"

	"github.com/shoemoney/devbox/internal/manifest"
)

// Neighbouring snapshots share a manifest; reading a chain must not load it twice,
// even when the cache cannot hold it.
func TestPathLogReusesNeighbourManifests(t *testing.T) {
	_, r, put := store(t)
	var snaps []Snapshot
	parent := ""
	for i := range 6 {
		id := put(manifest.Entry{Path: "f", Size: int64(i + 1)})
		snaps = append([]Snapshot{{ID: id, Parent: parent}}, snaps...)
		parent = id
	}
	gets, get := 0, r.get
	r = NewReader(func(h string) ([]byte, error) { gets++; return get(h) })
	r.limit = 0 // nothing fits
	events, _, _, err := r.PathLog(snaps, "", "f")
	if err != nil || len(events) != 6 || gets != 6 {
		t.Fatalf("events %d, loads %d, %v", len(events), gets, err)
	}
	if events[1].Entry.Size != 5 {
		t.Fatalf("event entry %+v", events[1])
	}
}
