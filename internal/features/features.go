// Package features lists what dae offers beyond the plain agent, in the order of the components
// screen.
package features

import (
	"github.com/anchor-inference/daedalus-cli/internal/agents"
	"github.com/anchor-inference/daedalus-cli/internal/auth"
	"github.com/anchor-inference/daedalus-cli/internal/browser"
	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/memory"
	"github.com/anchor-inference/daedalus-cli/internal/programs"
	"github.com/anchor-inference/daedalus-cli/internal/schedules"
	"github.com/anchor-inference/daedalus-cli/internal/searxng"
	"github.com/anchor-inference/daedalus-cli/internal/secrets"
	"github.com/anchor-inference/daedalus-cli/internal/service"
	"github.com/anchor-inference/daedalus-cli/internal/skills"
	"github.com/anchor-inference/daedalus-cli/internal/voice"
	"github.com/anchor-inference/daedalus-cli/internal/websearch"
)

// Places are what the features are made with.
type Places struct {
	ConfigDir, DataDir, Version string
	Store                       auth.Store
	Secrets                     *secrets.Keeper
}

// All makes every feature. Making one reads nothing and starts nothing.
func All(p Places) []feature.Feature {
	background := service.NewClient(p.ConfigDir, p.DataDir, p.Version)
	return []feature.Feature{
		service.New(background),
		programs.New(background, p.ConfigDir),
		schedules.New(background, p.ConfigDir),
		agents.NewFeature(background, p.ConfigDir),
		memory.Feature{Config: feature.Config{Dir: p.ConfigDir}},
		browser.Feature{Config: feature.Config{Dir: p.ConfigDir}, DataDir: p.DataDir},
		Secrets{Keeper: p.Secrets},
		skills.Feature{Store: skills.Store{ConfigDir: p.ConfigDir, DataDir: p.DataDir, Engine: engine.Alone(p.ConfigDir, p.DataDir, p.Version)}},
		websearch.New(p.ConfigDir, p.DataDir, p.Version, p.Store),
		searxng.New(p.DataDir),
		voice.New(p.ConfigDir, p.DataDir),
	}
}
