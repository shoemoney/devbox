package hub

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/pkg/proto"
)

func joinN(t *testing.T, base string, db interface{ CreateToken(string, int64) error }, tok string) proto.JoinResponse {
	t.Helper()
	if err := db.CreateToken(HashToken(tok), time.Now().Unix()+3600); err != nil {
		t.Fatal(err)
	}
	return joinWith(t, base, tok)
}

// TestLaunderingAttackRegression replays the exact three-step attack. An
// unassigned box C (same principal as everyone) learns the head manifest hash of
// a managed share from a side channel (/v1/peers), pushes that hash into its own
// share, and then downloads every chunk through the share it may read. Every step
// must be refused.
func TestLaunderingAttackRegression(t *testing.T) {
	base, db := testHub(t)
	a := joinN(t, base, db, "ta")
	if err := db.CreateManagedShare("secret", a.DeviceID, "/work/secret"); err != nil {
		t.Fatal(err)
	}
	secret := uploadSnapshot(t, base, a.Bearer, "secret", "", "TOP-SECRET-CONTENT")
	if st, b := do(t, "POST", base+proto.PathPush, a.Bearer, mustJSON(t, secret)); st != 200 {
		t.Fatalf("source push: %d %s", st, b)
	}
	c := joinN(t, base, db, "tc") // never assigned to "secret"
	if st, b := do(t, "POST", base+proto.PathPublish, c.Bearer, mustJSON(t, proto.PublishRequest{Share: "mine"})); st != 200 {
		t.Fatal(st, string(b))
	}

	// Step 1: learn the head through the roster endpoint.
	st, body := do(t, "GET", base+proto.PathPeers+"?share=secret", c.Bearer, nil)
	if st != http.StatusForbidden {
		t.Fatalf("step 1: /v1/peers leaked to an unassigned box: %d %s", st, body)
	}
	var roster proto.PeerRoster
	_ = json.Unmarshal(body, &roster)
	head := roster.Snapshot
	if head == "" {
		head = secret.ManifestHash // the attacker has the hash; steps 2 and 3 must hold regardless
	}
	// Step 2: claim that manifest in the box's own share.
	claim := proto.PushRequest{Share: "mine", ManifestHash: head, Chunks: secret.Chunks}
	if st, b := do(t, "POST", base+proto.PathPush, c.Bearer, mustJSON(t, claim)); st != http.StatusForbidden {
		t.Fatalf("step 2: laundering push accepted: %d %s", st, b)
	}
	// Step 3: read the chunk and the manifest.
	for _, h := range []string{chunk.Hash([]byte("TOP-SECRET-CONTENT")), head} {
		if st, b := do(t, "GET", base+proto.PathBlob+h, c.Bearer, nil); st != http.StatusForbidden {
			t.Fatalf("step 3: blob %s readable: %d %s", h, st, b)
		}
	}
	// /have must not confirm the content exists.
	st, body = do(t, "POST", base+proto.PathHave, c.Bearer, mustJSON(t, proto.HaveRequest{Hashes: []string{head}}))
	var hr proto.HaveResponse
	_ = json.Unmarshal(body, &hr)
	if st != 200 || len(hr.Missing) != 1 {
		t.Fatalf("have leaked existence: %d %s", st, body)
	}
	// Other read paths named by the review.
	for _, p := range []string{proto.PathMembers + "?share=secret"} {
		if st, _ := do(t, "GET", base+p, c.Bearer, nil); st != http.StatusForbidden {
			t.Fatalf("GET %s = %d", p, st)
		}
	}
	rep := proto.PeerReport{Share: "secret", Peers: []proto.PeerBytes{{Peer: a.DeviceID, Bytes: 10}}}
	if st, _ := do(t, "POST", base+proto.PathPeerReport, c.Bearer, mustJSON(t, rep)); st != http.StatusForbidden {
		t.Fatalf("peer-report accepted: %d", st)
	}
	// The assigned box is unaffected.
	if st, _ := do(t, "GET", base+proto.PathMembers+"?share=secret", a.Bearer, nil); st != 200 {
		t.Fatalf("assigned members: %d", st)
	}
	if st, _ := do(t, "GET", base+proto.PathBlob+secret.ManifestHash, a.Bearer, nil); st != 200 {
		t.Fatalf("assigned read: %d", st)
	}
	// A box that really holds the content may use it: uploading proves possession.
	own := uploadSnapshot(t, base, c.Bearer, "mine", "", "TOP-SECRET-CONTENT")
	if st, b := do(t, "POST", base+proto.PathPush, c.Bearer, mustJSON(t, own)); st != 200 {
		t.Fatalf("a box that uploads the bytes itself must be allowed: %d %s", st, b)
	}
}

// Identical content in two shares must not lock out a legitimate reader of one.
func TestSharedChunkStaysReadableThroughReadableShare(t *testing.T) {
	base, db := testHub(t)
	a, b := joinN(t, base, db, "ta"), joinN(t, base, db, "tb")
	for _, x := range []struct{ share, dev string }{{"p", a.DeviceID}, {"q", b.DeviceID}} {
		if err := db.CreateManagedShare(x.share, x.dev, "/work/"+x.share); err != nil {
			t.Fatal(err)
		}
	}
	rp := uploadSnapshot(t, base, a.Bearer, "p", "", "same")
	rq := uploadSnapshot(t, base, b.Bearer, "q", "", "same")
	if st, _ := do(t, "POST", base+proto.PathPush, a.Bearer, mustJSON(t, rp)); st != 200 {
		t.Fatal(st)
	}
	if st, _ := do(t, "POST", base+proto.PathPush, b.Bearer, mustJSON(t, rq)); st != 200 {
		t.Fatal(st)
	}
	h := chunk.Hash([]byte("same"))
	for _, who := range []proto.JoinResponse{a, b} {
		if st, _ := do(t, "GET", base+proto.PathBlob+h, who.Bearer, nil); st != 200 {
			t.Fatalf("legit reader locked out: %d", st)
		}
	}
}

// LAN rosters list only boxes assigned to a managed share.
func TestPeerRosterExcludesUnassigned(t *testing.T) {
	base, db := testHub(t)
	a := joinN(t, base, db, "ta")
	if err := db.CreateManagedShare("s", a.DeviceID, "/work/s"); err != nil {
		t.Fatal(err)
	}
	b := joinN(t, base, db, "tb")
	peers, err := db.ReadPeers("s")
	if err != nil || len(peers) != 1 || peers[0].ID != a.DeviceID {
		t.Fatalf("%v %v", peers, err)
	}
	if st, _ := do(t, "GET", base+proto.PathPeers+"?share=s", b.Bearer, nil); st != http.StatusForbidden {
		t.Fatal(st)
	}
	if st, _ := do(t, "GET", base+proto.PathPeers+"?share=s", a.Bearer, nil); st != 200 {
		t.Fatal(st)
	}
}

// A failed join-time assignment is recorded so the dashboard can show it.
func TestJoinAssignmentFailureIsRecorded(t *testing.T) {
	base, db := testHub(t)
	now := time.Now().Unix()
	if err := db.CreateShare("proj", "x", now); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateEnrollmentShare("id1", HashToken("badpath"), now*1000, now+600, "proj", "/etc/cron.d"); err != nil {
		t.Fatal(err)
	}
	j := joinWith(t, base, "badpath")
	boxes, _ := db.AssignmentBoxes()
	for _, bx := range boxes {
		if bx.DeviceID == j.DeviceID && bx.Share == "proj" && bx.State == "error" && bx.Error != "" {
			return
		}
	}
	t.Fatalf("failure not recorded: %+v", boxes)
}
