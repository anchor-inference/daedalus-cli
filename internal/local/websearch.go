package local

import (
	"github.com/anchor-inference/daedalus-cli/internal/tui"
	"github.com/anchor-inference/daedalus-cli/internal/websearch"
)

var _ tui.WebSearcher = (*Backend)(nil)

// WebSearch is the component of the web search, which asks the engine of this conversation.
func (b *Backend) WebSearch() tui.SearchKeeper {
	f, err := b.keeper.Feature(websearch.ID)
	if err != nil {
		return nil
	}
	if s, ok := f.(*websearch.Feature); ok {
		return s
	}
	return nil
}
