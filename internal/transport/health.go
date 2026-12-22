package transport

import (
	"context"
	"net/http"

	"github.com/shoemoney/devbox/pkg/proto"
)

// ReportHealth posts the daemon's health report.
func (c *Client) ReportHealth(ctx context.Context, r proto.HealthReport) error {
	return c.doContext(ctx, http.MethodPost, proto.PathHealth, true, r, nil)
}
