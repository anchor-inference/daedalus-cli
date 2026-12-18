// Package features lists what dae offers beyond the plain agent, in the order of the components
// screen.
package features

import (
	"github.com/anchor-inference/daedalus-cli/internal/auth"
	"github.com/anchor-inference/daedalus-cli/internal/browser"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/memory"
	"github.com/anchor-inference/daedalus-cli/internal/secrets"
	"github.com/anchor-inference/daedalus-cli/internal/skills"
)

// Places are what the features are made with.
type Places struct {
	ConfigDir, DataDir, Version string
	Store                       auth.Store
	Secrets                     *secrets.Keeper
}

// All makes every feature. Making one reads nothing and starts nothing.
func All(p Places) []feature.Feature {
	return []feature.Feature{
		memory.Feature{Config: feature.Config{Dir: p.ConfigDir}},
		browser.Feature{Config: feature.Config{Dir: p.ConfigDir}, DataDir: p.DataDir},
		Secrets{Keeper: p.Secrets},
		skills.Feature{Store: skills.Store{ConfigDir: p.ConfigDir, DataDir: p.DataDir}},
	}
}
