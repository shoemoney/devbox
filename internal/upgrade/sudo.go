package upgrade

import (
	"os"
	"os/user"
)

// Invoker is the person who ran a command through sudo.
type Invoker struct{ Name, UID, Home string }

// SudoInvoker reports who is behind sudo, or nil. Their per-user services are
// not visible to root's session.
func SudoInvoker() *Invoker {
	name := os.Getenv("SUDO_USER")
	if os.Geteuid() != 0 || name == "" || name == "root" {
		return nil
	}
	u, err := user.Lookup(name)
	if err != nil {
		return &Invoker{Name: name}
	}
	return &Invoker{Name: name, UID: u.Uid, Home: u.HomeDir}
}
