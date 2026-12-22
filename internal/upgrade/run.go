package upgrade

import (
	"context"
	"os/exec"
	"time"
)

// CommandTimeout bounds one service manager call. It is longer than systemd's
// own stop timeout.
var CommandTimeout = 2 * time.Minute

// RunBounded runs a command and returns its combined output, never hanging past
// CommandTimeout.
func RunBounded(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), CommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = time.Second // a child may hold the pipes open
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	return out, err
}
