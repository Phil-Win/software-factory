package main

import (
	"log"
	"os"

	"github.com/Phil-Win/software-factory/internal/config"
	"github.com/Phil-Win/software-factory/internal/factory"
	"github.com/Phil-Win/software-factory/internal/provider"
)

// available are the providers this engine has. Settings choose which are on and for which roles.
func available() []provider.Provider {
	return []provider.Provider{provider.NewClaude(nil)}
}

// startProviders builds the provider layer for cfg, logs the settings notes, and refuses to run a
// provider that is on while a setting that would bill it per use is present.
func startProviders(cfg *config.Config) (*factory.Providers, error) {
	ps, err := factory.NewProviders(cfg, available()...)
	if err != nil {
		return nil, err
	}
	for _, n := range cfg.Notes() {
		log.Printf("settings: %s", n)
	}
	if err := provider.CheckPaidUse(ps.On(), os.Getenv); err != nil {
		return nil, err
	}
	return ps, nil
}
