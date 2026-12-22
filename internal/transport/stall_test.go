package transport

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A hub that stops sending must not hold the caller, and so the mount lock.
func TestStalledDownloadIsAbandoned(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("some"))
		w.(http.Flusher).Flush()
		<-release
	}))
	defer srv.Close()
	defer close(release)
	old := blobIdle
	blobIdle = 100 * time.Millisecond
	defer func() { blobIdle = old }()
	done := make(chan error, 1)
	go func() { _, err := New(srv.URL).GetBlob("x"); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("want an error")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("still waiting")
	}
}
