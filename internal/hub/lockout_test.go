package hub

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/pkg/proto"
)

// A box that pulled a file (never uploaded it) must still be able to push its
// share when the same content also lives in another protected share it cannot
// read. Its own share vouches for the content.
func TestPulledSharedChunkDoesNotLockOutPush(t *testing.T) {
	base, db := testHub(t)
	a, b, c := joinN(t, base, db, "ta"), joinN(t, base, db, "tb"), joinN(t, base, db, "tc")
	for _, x := range []struct{ share, dev string }{{"p", a.DeviceID}, {"q", c.DeviceID}} {
		if err := db.CreateManagedShare(x.share, x.dev, "/work/"+x.share); err != nil {
			t.Fatal(err)
		}
	}
	rp := uploadSnapshot(t, base, a.Bearer, "p", "", "MIT LICENSE")
	st, body := do(t, "POST", base+proto.PathPush, a.Bearer, mustJSON(t, rp))
	if st != 200 {
		t.Fatalf("a push: %d %s", st, body)
	}
	var pr proto.PushResponse
	if err := json.Unmarshal(body, &pr); err != nil {
		t.Fatal(err)
	}
	if st, b := do(t, "POST", base+proto.PathPush, c.Bearer, mustJSON(t, uploadSnapshot(t, base, c.Bearer, "q", "", "MIT LICENSE"))); st != 200 {
		t.Fatalf("c push: %d %s", st, b)
	}
	if err := db.AssignShare(b.DeviceID, "p", "", "rw", ""); err != nil {
		t.Fatal(err)
	}
	// B edits a new file and pushes: LICENSE is only referenced, never uploaded by B.
	lic, edit := []byte("MIT LICENSE"), []byte("b's edit")
	eh := chunk.Hash(edit)
	if st, out := do(t, "PUT", base+proto.PathBlob+eh, b.Bearer, edit); st != http.StatusOK {
		t.Fatalf("upload %d %s", st, out)
	}
	mf := manifest.Manifest{Entries: []manifest.Entry{
		{Path: "LICENSE", Mode: 0644, Size: int64(len(lic)), Chunks: []string{chunk.Hash(lic)}},
		{Path: "edit.txt", Mode: 0644, Size: int64(len(edit)), Chunks: []string{eh}},
	}}
	mb, _ := mf.Marshal()
	mh := chunk.Hash(mb)
	if st, out := do(t, "PUT", base+proto.PathBlob+mh, b.Bearer, mb); st != http.StatusOK {
		t.Fatalf("manifest %d %s", st, out)
	}
	push := proto.PushRequest{Share: "p", Parent: pr.Snapshot, ManifestHash: mh, Chunks: []proto.ChunkRef{{Hash: chunk.Hash(lic), Size: int64(len(lic))}, {Hash: eh, Size: int64(len(edit))}}}
	if st, out := do(t, "POST", base+proto.PathPush, b.Bearer, mustJSON(t, push)); st != 200 {
		t.Fatalf("assigned box locked out of its own share: %d %s", st, out)
	}
}
