package websearch

import (
	"context"
	"fmt"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/feature"
)

func (f *Feature) Info() feature.Info {
	return feature.Info{
		ID:      ID,
		Title:   "Web search",
		Summary: "Which services search the web for the agent, and read difficult pages",
		Description: "The agent searches with the services you have a key for, in your order. One that has reached its limit or does not answer is left for the next. " +
			"With none set up, the model's own provider searches where it can, and otherwise Keenable, which answers without a key.\n\n" +
			"A service gets the query and nothing else of yours. Pages that WebFetch cannot read by itself, because they are drawn by a script or refuse it, can go to a reading service, if you choose one.",
	}
}

func (f *Feature) State(ctx context.Context) feature.State {
	all, err := f.Services(ctx)
	if err != nil {
		return feature.State{Condition: feature.Broken, Text: err.Error()}
	}
	var asked []string
	for _, s := range all.Services {
		if s.Ready && s.On {
			label := s.Label
			if s.Needs == NeedsModel && len(asked) > 0 {
				label = "the model's own search" // in the middle of a sentence
			}
			asked = append(asked, label)
		}
	}
	switch {
	case len(asked) == 0:
		return feature.State{Condition: feature.Off, Text: "every service is switched off"}
	case len(asked) > 3:
		asked = append(asked[:2], fmt.Sprintf("%d more", len(asked)-2))
	}
	return feature.State{Condition: feature.Ready, Text: strings.Join(asked, ", then ")}
}

const (
	keyPrefix  = "key-"
	noReader   = "none"
	keyReader  = "reader"
	keyAddress = "searxng"
)

func (f *Feature) Settings(ctx context.Context) []feature.Setting {
	all, err := f.Services(ctx)
	if err != nil {
		return nil
	}
	out := []feature.Setting{{Key: "services", Label: "Services and their order", Kind: feature.Open, Value: "/websearch",
		Help: "See how each service stands, put them in order, and try a search."}}
	readers := feature.Setting{Key: keyReader, Label: "Read difficult pages with", Kind: feature.Choice, Value: noReader,
		Help:    "It gets the address of a page that WebFetch could not read by itself. Addresses in your own network are never sent.",
		Options: []feature.Option{{Value: noReader, Label: "Nobody"}}}
	address := ""
	var keys []feature.Setting
	for _, s := range all.Services {
		if s.Reads {
			note := ""
			if !s.CanRead() {
				note = "needs its key first"
			}
			readers.Options = append(readers.Options, feature.Option{Value: s.ID, Label: s.Label, Note: note})
		}
		if s.ID == all.Reader {
			readers.Value = s.ID
		}
		if s.ID == SearXNG && s.From != "installed" {
			address = s.Address
		}
		if s.TakesKey() {
			help := "Get one at " + s.KeyURL + ". It is tried with one search before it is stored."
			if s.Needs == NeedsNothing {
				help = "It answers without a key as well; with one its limit is higher. " + help
			}
			if s.From != "" && !s.Stored() {
				help = "The key in " + s.From + " is used. " + help
			}
			keys = append(keys, feature.Setting{Key: keyPrefix + s.ID, Label: s.Label + " key", Kind: feature.Secret, Value: s.Stored(), Help: help})
		}
	}
	out = append(out, readers, feature.Setting{Key: keyAddress, Label: "SearXNG address", Kind: feature.Text, Value: address,
		Help: "Of an instance that runs already, such as http://127.0.0.1:8888. The SearXNG component installs one here and needs no address."})
	return append(out, keys...)
}

func (f *Feature) Set(ctx context.Context, key string, value any) error {
	text, _ := value.(string)
	id, isKey := strings.CutPrefix(key, keyPrefix)
	switch {
	case isKey:
		return f.SetKey(ctx, id, text)
	case key == keyReader:
		if text == noReader {
			text = ""
		}
		return f.SetReader(ctx, text)
	case key == keyAddress:
		return f.SetAddress(ctx, SearXNG, text)
	}
	return fmt.Errorf("the web search has no setting %q", key)
}
