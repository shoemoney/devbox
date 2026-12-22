package hub

import (
	"net/http"
	"testing"
	"time"

	"github.com/shoemoney/devbox/pkg/proto"
)

// Item 10: the cache reconciles with the database after a while.
func TestClientCacheExpires(t *testing.T) {
	old := clientCacheTTL
	clientCacheTTL = 50 * time.Millisecond
	t.Cleanup(func() { clientCacheTTL = old })
	base, db := testHub(t)
	db.AddDevice("d1", "box", []byte("pub"), 1)
	db.IssueBearer("d1", hashBearer("tok"))
	call := func() string {
		req, _ := http.NewRequest("GET", base+proto.PathAssignments, nil)
		req.Header.Set(proto.AuthHeader, "Bearer tok")
		req.Header.Set(proto.ClientHeader, "v2.7.0 linux/amd64")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		devs, _ := db.Devices()
		return devs[0].ClientVersion
	}
	call()
	db.SetDeviceClient("d1", "v0.0.1", "linux", "amd64") // changed behind the cache
	time.Sleep(60 * time.Millisecond)
	if got := call(); got != "v2.7.0" {
		t.Fatal(got)
	}
}
