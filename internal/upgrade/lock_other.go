//go:build !unix && !windows

package upgrade

func lockFile(string) (func(), error) { return func() {}, nil }
