package main

import (
	"testing"

	"github.com/gosuda/flats/internal/cli"
)

// init wires every hook of package cli: a command whose hook is nil answers "not wired".
func TestEveryCommandIsWired(t *testing.T) {
	if names := cli.Unwired(); len(names) != 0 {
		t.Errorf("cmd/flats leaves the cli hooks %v unwired", names)
	}
}
