// Package clihooks wires the hooks of package cli for a flats binary. Both
// entry points, cmd/flats and netbird/cmd/flats, call Wire from init, so the
// release archives and go install builds wire the same commands.
package clihooks

import (
	"github.com/gosuda/flats/internal/app"
	"github.com/gosuda/flats/internal/cli"
	"github.com/gosuda/flats/internal/runtime"
)

// Wire sets every hook of package cli (cli.Unwired names those still nil) and
// the usage texts of flats key and flats config.
func Wire() {
	cli.Serve = app.Serve
	cli.Worker = runtime.WorkerMain
	cli.Audit = app.AuditCommand
	cli.Backup = app.BackupCommand
	cli.Config = app.ConfigCommand
	cli.ConfigUsage = app.ConfigUsage
	cli.Key = app.KeyCommand
	cli.KeyUsage = app.KeyUsage
	cli.SecretKey = app.SecretKeyCommand
	cli.EnsureConfig = app.EnsureConfig
	cli.DataDir = app.DataDirOf
}
