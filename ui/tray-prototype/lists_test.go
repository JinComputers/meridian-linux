package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/JinComputers/meridian-desktop/core"
)

func setTestAppSupportEnv(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("HOME", tmp)
	return appSupportDir()
}

func TestReadTunnelDomainsFreshInstallAllTiers(t *testing.T) {
	setTestAppSupportEnv(t)

	// Премиум (пустой settings.json / свежая установка): должен получить базовый список.
	got := readTunnelDomains()
	if got != core.DefaultBlackRoutes {
		t.Fatalf("fresh premium install: readTunnelDomains() != core.DefaultBlackRoutes (len=%d, want %d)", len(got), len(core.DefaultBlackRoutes))
	}
	parsed := core.ParseDirectDomains(got)
	if len(parsed) != 79 {
		t.Fatalf("fresh premium install: parsed %d entries, want 79", len(parsed))
	}

	// Тариф «Базовый»: также получает единый базовый список, если файла нет.
	if err := saveSettings(settings{KeyTier: "basic"}); err != nil {
		t.Fatalf("saveSettings(basic): %v", err)
	}
	if gotBasic := readTunnelDomains(); gotBasic != core.DefaultBlackRoutes {
		t.Fatalf("fresh basic install: readTunnelDomains() != core.DefaultBlackRoutes")
	}
}

func TestReadTunnelDomainsPreservesExistingUserList(t *testing.T) {
	dir := setTestAppSupportEnv(t)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	custom := "example.org\n10.20.30.0/24\n"
	if err := os.WriteFile(filepath.Join(dir, "tunnel-domains.txt"), []byte(custom), 0o600); err != nil {
		t.Fatalf("WriteFile custom: %v", err)
	}
	if got := readTunnelDomains(); got != custom {
		t.Fatalf("existing custom list: got %q, want %q", got, custom)
	}

	// Явно сохранённый пустой файл пользователя тоже не должен подменяться дефолтом.
	if err := os.WriteFile(filepath.Join(dir, "tunnel-domains.txt"), nil, 0o600); err != nil {
		t.Fatalf("WriteFile empty: %v", err)
	}
	if got := readTunnelDomains(); got != "" {
		t.Fatalf("existing empty list: got %q, want empty string", got)
	}
}
