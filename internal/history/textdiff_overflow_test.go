package history

import (
	"strings"
	"testing"
)

// 65,536 squared wraps a 32-bit int to zero.
func TestUnifiedGuardDoesNotOverflow(t *testing.T) {
	a, b := strings.Repeat("a\n", 65535), strings.Repeat("b\n", 65535)
	if _, ok := Unified("a", "b", []byte(a), []byte(b)); ok {
		t.Fatal("diffed an oversized region")
	}
}
