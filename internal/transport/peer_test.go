package transport

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/shoemoney/devbox/internal/chunk"
)

type corruptPeer struct{}

func (corruptPeer) GetChunk(string, string) ([]byte, error) { return []byte("corrupt"), nil }
func (corruptPeer) Seed(string, string, string, []byte)     {}
func (corruptPeer) Flush(string)                            {}
func TestChunkPeerIntegrityBoundaryAndDefaultOff(t *testing.T) {
	data := []byte("correct")
	hash := chunk.Hash(data)
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/v1/blob/"+hash {
			t.Errorf("unexpected peer traffic: %s", r.URL.Path)
		}
		w.Write(data)
	}))
	defer srv.Close()
	c := New(srv.URL)
	if c.peer != nil {
		t.Fatal("LAN enabled by default")
	}
	if _, err := c.GetChunk(hash); err != nil {
		t.Fatal(err)
	}
	c.SetChunkPeer(corruptPeer{}, "share")
	if got, err := c.GetChunk(hash); err != nil || string(got) != string(data) {
		t.Fatalf("unverified peer bypassed hash check: %q %v", got, err)
	}
	if requests != 2 {
		t.Fatalf("hub fallback requests %d", requests)
	}
}
