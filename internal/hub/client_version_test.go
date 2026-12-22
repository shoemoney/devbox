package hub

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/shoemoney/devbox/pkg/proto"
)

func TestHubRecordsClientBuild(t *testing.T) {
	ttl := clientCacheTTL
	t.Cleanup(func() { clientCacheTTL = ttl })
	base, db := testHub(t)
	if err := db.AddDevice("d1", "box", []byte("pub"), time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if err := db.IssueBearer("d1", hashBearer("tok")); err != nil {
		t.Fatal(err)
	}
	call := func(header string) string {
		t.Helper()
		req, _ := http.NewRequest("GET", base+proto.PathAssignments, nil)
		req.Header.Set(proto.AuthHeader, "Bearer tok")
		if header != "" {
			req.Header.Set(proto.ClientHeader, header)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != 200 {
			t.Fatal(resp, err) // the header never fails a request
		}
		resp.Body.Close()
		devs, err := db.Devices()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(devs[0].ClientVersion + " " + devs[0].ClientOS + " " + devs[0].ClientArch)
	}
	if got := call("v2.7.0 linux/amd64"); got != "v2.7.0 linux amd64" {
		t.Fatal(got)
	}
	for _, bad := range []string{"v2.7.0", "v2 <script>/x", "v2.7.0 linux/amd64 extra", strings.Repeat("9", 41) + " linux/amd64", "v1 Linux/amd64"} {
		if got := call(bad); got != "v2.7.0 linux amd64" { // never erases
			t.Fatalf("%q left %q", bad, got)
		}
	}
	if got := call(""); got != "v2.7.0 linux amd64" {
		t.Fatal(got)
	}
	// Cached: an unchanged header does not touch the database again.
	if err := db.SetDeviceClient("d1", "marker", "x", "y"); err != nil {
		t.Fatal(err)
	}
	if got := call("v2.7.0 linux/amd64"); got != "marker x y" {
		t.Fatal(got)
	}
	clientCacheTTL = 0 // the next window
	if got := call("v2.8.0 linux/amd64"); got != "v2.8.0 linux amd64" {
		t.Fatal(got)
	}
}
