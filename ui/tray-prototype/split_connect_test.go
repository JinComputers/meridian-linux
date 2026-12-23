package main

import (
	"testing"

	"github.com/JinComputers/meridian-desktop/core"
)

func TestApplySplitTunnelOptions(t *testing.T) {
	setTestAppSupportEnv(t)

	// Fresh install in black mode uses DefaultBlackRoutes (79 entries) and zero AntiDPI on Linux.
	var black core.ControlConnectPayload
	applySplitTunnelOptions(&black, false, settings{}, readTunnelDomains())
	if !black.TunnelOnly || black.RUDirect {
		t.Fatalf("expected black mode flags, got %+v", black)
	}
	if len(black.TunnelDomains) != 79 {
		t.Fatalf("expected 79 default tunnel entries, got %d", len(black.TunnelDomains))
	}
	if black.AntiDPI != (core.AntiDPIGroups{}) {
		t.Fatalf("expected empty AntiDPI on non-Windows, got %+v", black.AntiDPI)
	}

	// White mode sets RUDirect and clears black-mode fields.
	var white core.ControlConnectPayload
	applySplitTunnelOptions(&white, true, settings{}, readTunnelDomains())
	if !white.RUDirect || white.TunnelOnly || len(white.TunnelDomains) != 0 {
		t.Fatalf("expected white mode flags, got %+v", white)
	}
}
