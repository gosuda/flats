package main

import (
	"testing"

	"github.com/gosuda/flats/internal/cli"
)

// init wires every hook of package cli, as in cmd/flats. This binary is the
// one in the release archives; a command whose hook is nil answers "not wired".
func TestEveryCommandIsWired(t *testing.T) {
	if names := cli.Unwired(); len(names) != 0 {
		t.Errorf("netbird/cmd/flats leaves the cli hooks %v unwired", names)
	}
}
