// Package browser is the component that lets the agent use web pages as a person does: it opens them,
// reads what shows, clicks, fills in forms, takes pictures, and looks at their console and network.
//
// The original is the browser of Daedalus, a service with a socket of its own: its app, its phone
// clients and its staff share one browser there, look at it live, take it over, and drive the person's
// own Chrome through an extension. Here one conversation uses one browser, and whoever wants to see it
// looks at its window. So the packages that do the work are carried over, and the service is not:
//
//   - netwall, the only way to the network, with the addresses no page may reach
//   - cdp, the protocol over the browser's pipe
//   - page, what the agent sees of a page and does on it, with the script js/page.js
//   - sensitive, which says what a person must agree to
//
// They are called in this process, with no protocol in between. A child process would have to carry every
// one of these calls over a pipe, for nothing that is needed: the pages already run in processes and a
// sandbox of Chromium's own, the debugging pipe ends Chromium when this program ends, however that
// happens, and a browser that outlives the conversation is what nobody wants. What that costs is that
// later changes of the original are carried over by hand. What was left out there on purpose: the live
// picture and the hand-over with it, recordings, the filling in of kept passwords, page scripts,
// extensions, the person's own Chrome, and the mouse that moves like a hand.
//
// Package chromium finds and starts the program and follows its tabs; it is new, and smaller than the
// original's.
package browser

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/anchor-inference/daedalus-cli/internal/browser/chromium"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
)

// ID is the component's name in the settings.
const ID = "browser"

// own is the setting for a Chromium that is downloaded, beside the ids of those installed.
const own = "own"

// Feature is the component.
type Feature struct {
	Config feature.Config
	// DataDir is the data folder of dae; everything of the component is in `browser` below it.
	DataDir string
}

var _ interface {
	feature.Feature
	feature.Installer
	feature.Tooled
} = Feature{}

func (f Feature) dir() string { return filepath.Join(f.DataDir, "browser") }

func (f Feature) Info() feature.Info {
	info := feature.Info{ID: ID, Title: "Browser", Summary: "The agent opens web pages, reads them, clicks and fills in forms",
		Description: "With a browser the agent can look at what it has built: open a page, click through it, take a picture, read its console and its requests. It can also use sites that a plain download does not show.\n\n" +
			"It is a browser of its own, with a profile of its own: it never sees your bookmarks, your passwords or the sites you are signed in to. Where a site needs you, it shows you the window and asks.\n\n" +
			"If Chrome, Chromium or Edge is on this machine, that program is used and nothing is downloaded. Otherwise a Chromium is, which takes about 450 MB on the disk. While a page is open it needs some 300 MB of memory, more on heavy pages; it ends with the conversation."}
	if b, err := ownBuild(); err == nil && (f.which() == own || f.which() == "" && len(chromium.Find()) == 0) && !f.downloaded(b.version) {
		info.Size = b.file.Size
	}
	return info
}

// which is the browser that was chosen, empty while none is.
func (f Feature) which() string {
	var id string
	f.Config.Get(ID, "browser", &id)
	return id
}

func (f Feature) on(key string) bool {
	var v bool
	f.Config.Get(ID, key, &v)
	return v
}

// places is which addresses that are not on the internet open without a question.
func (f Feature) places() string {
	places := "machine"
	f.Config.Get(ID, "private", &places)
	return places
}

// program is the browser to start and what to call it, or why there is none.
func (f Feature) program() (chromium.Installed, error) {
	id := f.which()
	if id != own {
		found := chromium.Find()
		if i := slices.IndexFunc(found, func(b chromium.Installed) bool { return b.ID == id }); i >= 0 {
			return found[i], nil
		}
		return chromium.Installed{}, errors.New("the browser that was chosen is not on this machine any more: choose another one, or install this component again")
	}
	path, version := f.ownProgram()
	if path == "" {
		return chromium.Installed{}, errors.New("its Chromium is not downloaded yet: install it, or choose a browser of this machine")
	}
	return chromium.Installed{ID: own, Name: "Chromium " + version, Path: path}, nil
}

func (f Feature) State(ctx context.Context) feature.State {
	if why := unusable(); why != "" {
		return feature.State{Condition: feature.Unavailable, Text: why}
	}
	if f.which() == "" {
		if found := chromium.Find(); len(found) > 0 {
			return feature.State{Condition: feature.Missing, Text: "Not installed. " + found[0].Name + " is here and would be used, with a profile of its own"}
		}
		if _, err := ownBuild(); err != nil {
			return feature.State{Condition: feature.Unavailable, Text: err.Error()}
		}
		return feature.State{Condition: feature.Missing, Text: "Not installed"}
	}
	program, err := f.program()
	if err != nil {
		return feature.State{Condition: feature.Broken, Text: err.Error()}
	}
	if program.ID == own {
		if why := f.missing(ctx, program.Path); why != "" {
			return feature.State{Condition: feature.Broken, Text: why}
		}
	}
	if !f.Config.On(ID, true) {
		return feature.State{Condition: feature.Off, Text: "The agent does not see it"}
	}
	text := program.Name + ", with a profile of its own"
	if b, err := ownBuild(); err == nil && program.ID == own && !f.downloaded(b.version) {
		text = program.Name + ". `dae components install browser` brings " + b.version
	}
	return feature.State{Condition: feature.Ready, Text: text}
}

func (f Feature) Settings(context.Context) []feature.Setting {
	var browsers []feature.Option
	for _, b := range chromium.Find() {
		browsers = append(browsers, feature.Option{Value: b.ID, Label: b.Name, Note: "the one of this machine"})
	}
	if b, err := ownBuild(); err == nil {
		note := fmt.Sprintf("downloaded, %d MB", b.file.Size/1_000_000)
		if path, _ := f.ownProgram(); path != "" {
			note = "downloaded"
		}
		browsers = append(browsers, feature.Option{Value: own, Label: "A Chromium of its own", Note: note})
	}
	return []feature.Setting{
		{Key: feature.Enabled, Label: "Use the browser", Kind: feature.Toggle, Value: f.Config.On(ID, true),
			Help: "Off, it stays installed and the agent does not see it."},
		{Key: "browser", Label: "Which one", Kind: feature.Choice, Value: f.which(), Options: browsers,
			Help: "Whichever it is, it runs with a profile of its own, apart from your bookmarks, passwords and sign-ins."},
		{Key: "window", Label: "Show the window", Kind: feature.Toggle, Value: f.on("window"),
			Help: "Watch the agent at work. Off, the browser runs unseen, and its window comes up when a page needs you."},
		{Key: "keep", Label: "Stay signed in", Kind: feature.Toggle, Value: f.on("keep"),
			Help: "Keeps the cookies and the history of the agent's browser for later conversations. Off, each conversation begins with a clean browser and leaves nothing behind."},
		{Key: "private", Label: "Addresses not on the internet", Kind: feature.Choice, Value: f.places(),
			Help:    "Without a question the agent opens the pages of this machine, such as the server it works on. Others on your network may be a router or somebody's files. A page from the internet never reaches either.",
			Options: []feature.Option{{Value: "machine", Label: "This machine, ask for others"}, {Value: "all", Label: "All of them"}, {Value: "ask", Label: "Ask for every one"}}},
		{Key: "forget", Label: "Sign out everywhere", Kind: feature.Action, Help: "Deletes the kept profile: all cookies and the history of the agent's browser."},
	}
}

func (f Feature) Set(_ context.Context, key string, value any) error {
	switch key {
	case feature.Enabled, "window", "keep":
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("%s is on or off", key)
		}
	case "browser", "private":
	case "forget":
		p, err := takeProfile(f.kept())
		if err != nil {
			return errors.New("a conversation uses the browser now; end it first")
		}
		defer p.release()
		return os.RemoveAll(p.path())
	default:
		return fmt.Errorf("the browser has no setting %q", key)
	}
	return f.Config.Set(ID, key, value)
}

// Tools are those of one conversation. The browser itself starts with the first call.
func (f Feature) Tools(s feature.Session) (feature.Toolbox, error) {
	return newToolbox(f, s), nil
}
