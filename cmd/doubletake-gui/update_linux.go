//go:build linux && cgo && desktop

package main

import (
	"context"

	"doubletake/internal/daemon"
)

// On Linux DoubleTake is installed from the Debian package, which the
// system's package manager updates.
func (b *backend) startUpdateChecks(context.Context) {}

func (b *backend) installUpdate() daemon.Response {
	return daemon.Response{Error: "updates are installed through the system's package manager"}
}

func firstFrameShown() {}
