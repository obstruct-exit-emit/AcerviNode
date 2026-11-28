package main

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/acervinode/acervinode/internal/config"
	"github.com/acervinode/acervinode/internal/debrid"
)

// A fresh install has no keys, so the default is whichever entry registered
// first (alldebrid). A key pasted in afterwards did not move it, and the
// compat shims ask the registry directly, so every *arr add failed with "no
// provider configured" until a restart. Found live with a premiumize key.
func TestKeyAddedLive_AddsResolveToTheConfiguredProvider(t *testing.T) {
	ctx := context.Background()
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	cfg, err := config.Load(configPath)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	registry, s := setupProviders(cfg, configPath)
	before := registry.Default()

	if err := s.SetProviderAPIKey(ctx, "premiumize", "k"); err != nil {
		t.Fatalf("SetProviderAPIKey() error = %v", err)
	}

	for _, kind := range []debrid.Kind{debrid.KindTorrent, debrid.KindUsenet, debrid.KindWebDL} {
		if got := registry.DefaultNameFor(kind); got != "premiumize" {
			t.Errorf("DefaultNameFor(%s) = %q, want premiumize", kind, got)
		}
	}
	if p := registry.DefaultTorrent(); p == nil || !p.Configured() {
		t.Errorf("DefaultTorrent() is not configured; a Sonarr torrent add would fail")
	}
	if p := registry.DefaultUsenet(); p == nil || !p.Configured() {
		t.Errorf("DefaultUsenet() is not configured; a Sonarr usenet add would fail")
	}
	// The setting itself is not repointed: the Settings page shows the
	// mismatch, and a key for it brings adds straight back.
	if got := registry.Default(); got != before {
		t.Errorf("Default() = %q, want it left at %q", got, before)
	}
	if err := s.SetProviderAPIKey(ctx, before, "k2"); err != nil {
		t.Fatalf("SetProviderAPIKey(%s) error = %v", before, err)
	}
	if got := registry.DefaultNameFor(debrid.KindTorrent); got != before {
		t.Errorf("DefaultNameFor(torrent) = %q once the default has a key, want %q", got, before)
	}
}
