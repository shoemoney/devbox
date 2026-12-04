package hub

import "github.com/shoemoney/devbox/internal/hub/meta"

func ValidateShareName(name string, existing []string) error {
	return meta.ValidateShareName(name, existing)
}
