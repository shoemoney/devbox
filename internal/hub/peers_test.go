package hub

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/identity"
	"github.com/shoemoney/devbox/internal/transport"
	"github.com/shoemoney/devbox/pkg/proto"
)

func TestPeerRosterAuthorizationAndReports(t *testing.T) {
	// Peer reports aggregate and rate-limit per wall-clock minute. Start well
	// clear of a minute boundary so every report lands in the same bucket;
	// crossing one splits the aggregate row and resets the rate limit.
	if sec := time.Now().Second(); sec >= 45 {
		time.Sleep(time.Duration(61-sec) * time.Second)
	}
	db, err := meta.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := blobstore.NewDisk(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(NewServer(db, store).Handler())
	defer srv.Close()
	join := func(name string) (*transport.Client, string) {
		t.Helper()
		id, err := identity.Generate()
		if err != nil {
			t.Fatal(err)
		}
		if err := db.CreateToken(HashToken(name), time.Now().Unix()+3600); err != nil {
			t.Fatal(err)
		}
		c := transport.New(srv.URL)
		resp, err := c.Join(name, name, id.Pub, id.Priv)
		if err != nil {
			t.Fatal(err)
		}
		return c, resp.DeviceID
	}
	a, aid := join("a")
	b, bid := join("b")
	if err := a.Publish("share"); err != nil {
		t.Fatal(err)
	}
	r, err := a.PeerRoster("share")
	if err != nil || len(r.Devices) != 2 || r.Expires > time.Now().Unix()+30 {
		t.Fatalf("roster: %+v %v", r, err)
	}
	if _, err := a.PeerRoster("missing"); err == nil {
		t.Fatal("nonexistent share authorized")
	}
	if err := db.EnsurePrincipal("outsider", "outsider", time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDevicePrincipal(bid, "outsider"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetMember("share", "owner", meta.RoleOwner, true); err != nil {
		t.Fatal(err)
	}
	if _, err := b.PeerRoster("share"); err == nil {
		t.Fatal("non-member got roster")
	}
	if err := b.ReportPeers(proto.PeerReport{Share: "share", Peers: []proto.PeerBytes{{Peer: aid, Bytes: 1}}}); err == nil {
		t.Fatal("non-member reporter accepted")
	}
	if err := a.ReportPeers(proto.PeerReport{Share: "share", Peers: []proto.PeerBytes{{Peer: bid, Bytes: 1}}}); err == nil {
		t.Fatal("non-member claimed peer accepted")
	}
	r, err = a.PeerRoster("share")
	if err != nil || len(r.Devices) != 1 {
		t.Fatalf("non-member leaked: %+v %v", r, err)
	}
	if err := db.SetMember("share", "outsider", meta.RoleViewer, false); err != nil {
		t.Fatal(err)
	}
	if err := b.ReportPeers(proto.PeerReport{Share: "share", Peers: []proto.PeerBytes{{Peer: aid, Bytes: 12345}}}); err != nil {
		t.Fatal(err)
	}
	transfers, err := db.PeerTransfers()
	if err != nil || len(transfers) != 1 || transfers[0].Bytes != 12345 || transfers[0].Device != bid || transfers[0].Peer != aid {
		t.Fatalf("durable peer telemetry: %+v %v", transfers, err)
	}
	if err := b.ReportPeers(proto.PeerReport{Share: "share", Peers: []proto.PeerBytes{{Peer: aid, Bytes: -1}}}); err == nil {
		t.Fatal("accepted negative report")
	}
	// Dashboard is disabled. Flooding must aggregate, rate limit, cap claims,
	// and prune an old peer row without any dashboard worker.
	if err := b.ReportPeers(proto.PeerReport{Share: "share", Peers: []proto.PeerBytes{{Peer: aid, Bytes: 2 << 30}}}); err == nil {
		t.Fatal("implausible bytes accepted")
	}
	payload, _ := json.Marshal(proto.PeerBytes{Peer: aid, Bytes: 100})
	if _, err := db.AddActivity(meta.Activity{TS: time.Now().Add(-48 * time.Hour).UnixMilli(), Device: bid, Share: "share", Type: "peer", Payload: payload}); err != nil {
		t.Fatal(err)
	}
	rejected := 0
	for i := 0; i < 80; i++ {
		if err := b.ReportPeers(proto.PeerReport{Share: "share", Peers: []proto.PeerBytes{{Peer: aid, Bytes: 32 << 20}}}); err != nil {
			rejected++
		}
	}
	if rejected == 0 {
		t.Fatal("report flood was not rate limited")
	}
	rows, err := db.ActivityLog(meta.ActivityFilter{Type: "peer", Limit: 200})
	if err != nil || len(rows) != 1 {
		t.Fatalf("unbounded/unpruned rows: %d %v", len(rows), err)
	}
	transfers, err = db.PeerTransfers()
	if err != nil || len(transfers) != 1 || transfers[0].Bytes > 1<<30 {
		t.Fatalf("uncapped aggregate: %+v %v", transfers, err)
	}
	if err := db.Revoke(bid); err != nil {
		t.Fatal(err)
	}
	if _, err := b.PeerRoster("share"); err == nil {
		t.Fatal("revoked device got roster")
	}
	r, err = a.PeerRoster("share")
	if err != nil || len(r.Devices) != 1 {
		t.Fatalf("revoked device in roster: %+v %v", r, err)
	}
}
