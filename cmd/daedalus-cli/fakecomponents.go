//go:build fakecomponents

package main

import (
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/feature/featuretest"
	"github.com/anchor-inference/daedalus-cli/internal/features"
)

// With this tag the program has made-up components, for a test that runs it as a person does.
func init() {
	makeFeatures = func(p features.Places) []feature.Feature { return featuretest.All(p.ConfigDir, p.DataDir) }
}
