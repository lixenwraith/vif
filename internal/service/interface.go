package service

import (
	"github.com/lixenwraith/vif/internal/engine"
)

// Service is a lifecycle-managed external resource (I/O boundary).
// Hub drives Init → Start → Stop in dependency order with rollback.
type Service interface {
	Name() string
	// Dependencies lists service names required before this one
	Dependencies() []string
	// Init acquires resources; no background goroutines
	Init() error
	// Start begins background work
	Start() error
	// Stop releases resources; idempotent
	Stop() error
}

// ResourceContributor attaches service capabilities to the ECS resource set.
// Called by Hub.BindResources after InitAll, in dependency order.
type ResourceContributor interface {
	Contribute(r *engine.Resource)
}

// AudioSource names the audio documents a run found on disk: the bank's own, each
// read over the binary's by name, and the player's music and sounds, read over both.
// An empty path leaves what the binary embeds.
type AudioSource struct {
	BankSounds []string // in the bank's load order
	BankMusic  string
	MusicPath  string
	SoundPath  string
}
