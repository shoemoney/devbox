package main

import (
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/config"
)

func TestFindRestoreMountRefusesReadOnly(t *testing.T) {
	ro := config.Mount{Share: "s", Local: "/ro", ReadOnly: true}
	rw := config.Mount{Share: "s", Local: "/rw"}
	if m, err := findRestoreMount([]config.Mount{ro, rw}, "s"); err != nil || m.Local != "/rw" {
		t.Fatalf("got %+v, %v; want the writable mount", m, err)
	}
	if _, err := findRestoreMount([]config.Mount{ro}, "s"); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("err = %v, want a read-only refusal", err)
	}
	if _, err := findRestoreMount(nil, "s"); err == nil {
		t.Fatal("want an error for a share that is not mounted")
	}
}
