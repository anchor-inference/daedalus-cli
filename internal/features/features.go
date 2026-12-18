// Package features lists what dae offers beyond the plain agent, in the order of the components
// screen.
package features

import (
	"github.com/anchor-inference/daedalus-cli/internal/auth"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/skills"
)

// Places are what the features are made with.
type Places struct {
	ConfigDir, DataDir, Version string
	Store                       auth.Store
}

// All makes every feature. Making one reads nothing and starts nothing.
func All(p Places) []feature.Feature {
	return []feature.Feature{
		skills.Feature{Store: skills.Store{ConfigDir: p.ConfigDir, DataDir: p.DataDir}},
	}
}
