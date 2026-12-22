package transport

import (
	"net/http"
	"runtime"

	"github.com/shoemoney/devbox/pkg/proto"
)

// Version is the client build reported to the hub. The command sets it.
var Version = "0.0.0-dev"

// send is the single exit for hub requests.
func (c *Client) send(req *http.Request) (*http.Response, error) {
	req.Header.Set(proto.ClientHeader, Version+" "+runtime.GOOS+"/"+runtime.GOARCH)
	return c.hc.Do(req)
}
