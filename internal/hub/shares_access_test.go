package hub

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/pkg/proto"
)

// snapshot uploads one file and returns the push request that publishes it.
func uploadSnapshot(t *testing.T, base, bearer, share, parent, content string) proto.PushRequest {
	t.Helper()
	data := []byte(content)
	ch := chunk.Hash(data)
	if st, b := do(t, "PUT", base+proto.PathBlob+ch, bearer, data); st != http.StatusOK {
		t.Fatalf("chunk upload %d %s", st, b)
	}
	mf := manifest.Manifest{Entries: []manifest.Entry{{Path: "f.txt", Mode: 0644, Size: int64(len(data)), Chunks: []string{ch}}}}
	mb, _ := mf.Marshal()
	mh := chunk.Hash(mb)
	if st, b := do(t, "PUT", base+proto.PathBlob+mh, bearer, mb); st != http.StatusOK {
		t.Fatalf("manifest upload %d %s", st, b)
	}
	return proto.PushRequest{Share: share, Parent: parent, ManifestHash: mh, Chunks: []proto.ChunkRef{{Hash: ch, Size: int64(len(data))}}}
}

// TestPerDeviceShareAccess covers the managed-share access rules: a share with
// assignments is deny-by-default per device, removal revokes at once, and a
// legacy share keeps rw for every box that was already syncing it.
func TestPerDeviceShareAccess(t *testing.T) {
	base, db := testHub(t)
	now := time.Now().Unix()
	join := func(tok string) proto.JoinResponse {
		if err := db.CreateToken(HashToken(tok), now+3600); err != nil {
			t.Fatal(err)
		}
		return joinWith(t, base, tok)
	}
	a, b := join("ta"), join("tb")
	if st, body := do(t, "POST", base+proto.PathPublish, b.Bearer, mustJSON(t, proto.PublishRequest{Share: "proj"})); st != 200 {
		t.Fatal(st, string(body))
	}
	push := func(who proto.JoinResponse, req proto.PushRequest) int {
		st, _ := do(t, "POST", base+proto.PathPush, who.Bearer, mustJSON(t, req))
		return st
	}
	// Legacy: B and A both push and read; C (never synced) is also open, as before.
	r1 := uploadSnapshot(t, base, b.Bearer, "proj", "", "one")
	if st := push(b, r1); st != 200 {
		t.Fatalf("legacy push by b: %d", st)
	}
	r2 := uploadSnapshot(t, base, a.Bearer, "proj", r1.ManifestHash, "two")
	if st := push(a, r2); st != 200 {
		t.Fatalf("legacy push by a: %d", st)
	}
	if st, _ := do(t, "GET", base+proto.PathHead+"?share=proj", b.Bearer, nil); st != 200 {
		t.Fatalf("legacy head must stay open: %d", st)
	}

	// Assign A. Every box that could read the legacy share is adopted (B; a box
	// that only pulls leaves no trace, so adoption does not depend on history).
	adopted, err := db.AssignShareAdopt(deviceOf(t, a), "proj", "/work/proj", "rw", "")
	if err != nil || adopted != 1 {
		t.Fatalf("adopted=%d err=%v", adopted, err)
	}
	r3 := uploadSnapshot(t, base, b.Bearer, "proj", r2.ManifestHash, "three")
	if st := push(b, r3); st != 200 {
		t.Fatalf("adopted legacy box must keep rw, got %d", st)
	}
	if st, _ := do(t, "GET", base+proto.PathHead+"?share=proj", b.Bearer, nil); st != 200 {
		t.Fatalf("adopted head: %d", st)
	}

	c := join("tc") // enrolled after the share became managed: never assigned
	// C is not assigned: 403 on push, head, log, manifest blob and chunk blob.
	chunkOf := chunk.Hash([]byte("three"))
	r4 := uploadSnapshot(t, base, c.Bearer, "proj", r3.ManifestHash, "four")
	denied := func(who proto.JoinResponse, label string) {
		t.Helper()
		if st := push(who, r4); st != http.StatusForbidden {
			t.Fatalf("%s push %d", label, st)
		}
		for _, p := range []string{proto.PathHead + "?share=proj", proto.PathLog + "?share=proj", proto.PathBlob + r3.ManifestHash, proto.PathBlob + chunkOf} {
			if st, body := do(t, "GET", base+p, who.Bearer, nil); st != http.StatusForbidden || strings.Contains(string(body), "three") {
				t.Fatalf("%s GET %s = %d %s", label, p, st, body)
			}
		}
	}
	denied(c, "unassigned")
	for _, p := range []string{proto.PathHead + "?share=proj", proto.PathLog + "?share=proj", proto.PathBlob + r3.ManifestHash, proto.PathBlob + chunkOf} {
		if st, _ := do(t, "GET", base+p, a.Bearer, nil); st != 200 {
			t.Fatalf("assigned box GET %s = %d", p, st)
		}
	}

	// Removing B's assignment revokes it immediately.
	if ok, err := db.RemoveAssignment(deviceOf(t, b), "proj"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	denied(b, "removed")
	if st, _ := do(t, "GET", base+proto.PathHead+"?share=proj", a.Bearer, nil); st != 200 {
		t.Fatalf("remaining box lost access: %d", st)
	}
}

func deviceOf(t *testing.T, j proto.JoinResponse) string {
	t.Helper()
	return j.DeviceID
}

// A read-only assignment can read but not push, and the publish_from source may
// push before the first snapshot while others may not.
func TestReadOnlyAndSourceAssignments(t *testing.T) {
	base, db := testHub(t)
	now := time.Now().Unix()
	join := func(tok string) proto.JoinResponse {
		if err := db.CreateToken(HashToken(tok), now+3600); err != nil {
			t.Fatal(err)
		}
		return joinWith(t, base, tok)
	}
	src, ro := join("s"), join("r")
	if err := db.CreateManagedShare("fresh", src.DeviceID, "/work/fresh"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AssignShareAdopt(ro.DeviceID, "fresh", "/x/fresh", "ro", ""); err != nil {
		t.Fatal(err)
	}
	req := uploadSnapshot(t, base, src.Bearer, "fresh", "", "hello")
	if st, _ := do(t, "POST", base+proto.PathPush, ro.Bearer, mustJSON(t, req)); st != http.StatusForbidden {
		t.Fatalf("ro box pushed: %d", st)
	}
	if st, b := do(t, "POST", base+proto.PathPush, src.Bearer, mustJSON(t, req)); st != 200 {
		t.Fatalf("source push: %d %s", st, b)
	}
	if st, _ := do(t, "GET", base+proto.PathHead+"?share=fresh", ro.Bearer, nil); st != 200 {
		t.Fatalf("ro read: %d", st)
	}
}

func TestManualStatusNeedsAccess(t *testing.T) {
	base, db := testHub(t)
	now := time.Now().Unix()
	for _, tok := range []string{"a", "b"} {
		if err := db.CreateToken(HashToken(tok), now+3600); err != nil {
			t.Fatal(err)
		}
	}
	a, b := joinWith(t, base, "a"), joinWith(t, base, "b")
	if err := db.CreateManagedShare("proj", a.DeviceID, "/work/proj"); err != nil {
		t.Fatal(err)
	}
	st := proto.AssignmentStatus{Share: "proj", Path: "/work/proj", Mode: "rw", State: "manual"}
	if code, _ := do(t, "POST", base+proto.PathAssignmentStatus, b.Bearer, mustJSON(t, st)); code != http.StatusForbidden {
		t.Fatalf("unassigned manual report accepted: %d", code)
	}
	st.Share = "nonexistent"
	if code, _ := do(t, "POST", base+proto.PathAssignmentStatus, a.Bearer, mustJSON(t, st)); code != http.StatusForbidden {
		t.Fatalf("report for a missing share accepted: %d", code)
	}
	st.Share = "proj"
	if code, _ := do(t, "POST", base+proto.PathAssignmentStatus, a.Bearer, mustJSON(t, st)); code != 200 {
		t.Fatalf("assigned manual report refused: %d", code)
	}
	boxes, _ := db.AssignmentBoxes()
	for _, bx := range boxes {
		if bx.DeviceID == b.DeviceID {
			t.Fatalf("stored a report from an unassigned box: %+v", bx)
		}
	}
}

// An enrollment line that picked a share gives the joining box a managed assignment.
func TestEnrollShareBecomesAssignmentOnJoin(t *testing.T) {
	base, db := testHub(t)
	now := time.Now().Unix()
	tok := "enrolltoken"
	if err := db.CreateShare("proj", "x", now); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateEnrollmentShare("id1", HashToken(tok), now*1000, now+600, "proj", "~/Dev/proj"); err != nil {
		t.Fatal(err)
	}
	j := joinWith(t, base, tok)
	as, err := db.Assignments(j.DeviceID)
	if err != nil || len(as) != 1 || as[0].Share != "proj" || as[0].Path != "~/Dev/proj" || as[0].Mode != "rw" || as[0].Desired != "present" {
		t.Fatalf("%+v %v", as, err)
	}
}

// A deleted share: boxes read desired=removed, pushes and publishes fail
// cleanly, nothing recreates the name, and an explicit create brings it back.
func TestDeletedShareTombstone(t *testing.T) {
	base, db := testHub(t)
	if err := db.CreateToken(HashToken("tx"), time.Now().Unix()+3600); err != nil {
		t.Fatal(err)
	}
	a := joinWith(t, base, "tx")
	if st, body := do(t, "POST", base+proto.PathPublish, a.Bearer, mustJSON(t, proto.PublishRequest{Share: "proj"})); st != 200 {
		t.Fatal(st, string(body))
	}
	if _, err := db.AssignShareAdopt(deviceOf(t, a), "proj", "/work/proj", "rw", ""); err != nil {
		t.Fatal(err)
	}
	r1 := uploadSnapshot(t, base, a.Bearer, "proj", "", "one")
	if st, b := do(t, "POST", base+proto.PathPush, a.Bearer, mustJSON(t, r1)); st != 200 {
		t.Fatal(st, string(b))
	}
	devices, err := db.DeleteManagedShare("proj", nil)
	if err != nil || len(devices) != 1 {
		t.Fatalf("%v %v", devices, err)
	}
	st, body := do(t, "GET", base+proto.PathAssignments, a.Bearer, nil)
	if st != 200 || !strings.Contains(string(body), `"removed"`) {
		t.Fatalf("assignments %d %s", st, body)
	}
	r2 := uploadSnapshot(t, base, a.Bearer, "proj", r1.ManifestHash, "two")
	if st, _ := do(t, "POST", base+proto.PathPush, a.Bearer, mustJSON(t, r2)); st != 404 && st != 403 {
		t.Fatalf("push to deleted share: %d", st)
	}
	st, body = do(t, "POST", base+proto.PathPublish, a.Bearer, mustJSON(t, proto.PublishRequest{Share: "proj"}))
	if st == 200 || !strings.Contains(string(body), "pick another name (recommended)") {
		t.Fatalf("publish of deleted name: %d %s", st, body)
	}
	if st, _ := do(t, "GET", base+proto.PathHead+"?share=proj", a.Bearer, nil); st != 404 && st != 403 {
		t.Fatalf("head of deleted share: %d", st)
	}
	if names, _ := db.ShareNames(); len(names) != 0 {
		t.Fatalf("share recreated: %v", names)
	}
	if err := db.CreateManagedShare("proj", "", ""); err != nil {
		t.Fatal(err)
	}
	if names, _ := db.ShareNames(); len(names) != 1 {
		t.Fatalf("not re-created: %v", names)
	}
}
