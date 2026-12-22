package transport

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"

	"github.com/shoemoney/devbox/pkg/proto"
)

func TestEveryRequestCarriesClientHeader(t *testing.T) {
	old := Version
	Version = "v9.8.7"
	t.Cleanup(func() { Version = old })
	var missing []string
	n := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		if r.Header.Get(proto.ClientHeader) != "v9.8.7 "+runtime.GOOS+"/"+runtime.GOARCH {
			missing = append(missing, r.URL.Path)
		}
		w.Write([]byte("{}"))
	}))
	defer ts.Close()
	c := New(ts.URL)
	_, _ = c.Head("s")            // control call
	_ = c.PutBlob("h", []byte{1}) // upload
	_, _ = c.GetBlob("h")         // download
	_ = c.Events(context.Background(), "", func(proto.Event) {})
	_, _ = c.HubDate()
	if n < 5 || missing != nil {
		t.Fatalf("%d requests, without header: %v", n, missing)
	}
}
