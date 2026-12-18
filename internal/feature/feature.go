// Package feature is what dae offers beyond the plain agent, each thing under one shape: what it is,
// whether it is here, how it is installed, its settings, and the tools it gives the agent. The
// components screen, `dae components` and the setup draw any of them from that alone, so a new one
// needs no screen of its own.
//
// A feature's package implements Feature and whichever of Installer and Tooled it has an answer for,
// and is listed in internal/features.
package feature

import (
	"context"
	"errors"
	"log/slog"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/hands"
	"github.com/anchor-inference/daedalus-cli/internal/tether"
)

// Feature is one row of the components screen. Its methods are called from several goroutines.
type Feature interface {
	Info() Info
	// State looks; it never assumes. It answers within a second, from this machine alone.
	State(ctx context.Context) State
	// Settings are its rows on the right of the screen, as they are now. They are asked for only while
	// the feature is here.
	Settings(ctx context.Context) []Setting
	// Set changes one of them and keeps it. A Number arrives as float64, already within its bounds, and a
	// Choice as one of its options; "" forgets a Secret. The error is for the person.
	Set(ctx context.Context, key string, value any) error
}

// Info says what a feature is. It does not change while the program runs.
type Info struct {
	// ID is its name on the command line and in the settings: lower case, with hyphens.
	ID    string
	Title string
	// Summary is one line, Description what a person reads before they install it or switch it on:
	// plain paragraphs, with what it costs them.
	Summary     string
	Description string
	// Size is what an installation downloads, in bytes, 0 when there is nothing to download.
	Size int64
	// Background says what stops working without the background service, as the end of "You lose …".
	// Empty for a feature that does not need it. The warning before the service is switched off is
	// made of these lines, so a feature that needs the service must say so here.
	Background string
	// OffAtFirst is a feature a person has to switch on. The standard settings of the setup leave it off.
	OffAtFirst bool
}

// Service is the id of the background service, the one feature others need.
const Service = "service"

// Condition is where a feature stands.
type Condition string

const (
	Ready Condition = "ready"
	// Off is here and switched off.
	Off Condition = "off"
	// Missing can be installed, Unavailable cannot be used on this machine; State.Text says why.
	Missing     Condition = "missing"
	Unavailable Condition = "unavailable"
	// Broken is here and does not work.
	Broken Condition = "broken"
)

// State is what was found.
type State struct {
	Condition Condition
	// Text is one line for the person: the version, the folder, what is wrong and what helps.
	Text string
}

// Kind is how a setting is drawn and changed.
type Kind string

const (
	Toggle Kind = "toggle" // bool
	Choice Kind = "choice" // string, one of Options
	Number Kind = "number" // float64, between Min and Max
	Text   Kind = "text"   // string
	// Secret is a string that is never shown: Value is whether there is one.
	Secret Kind = "secret"
	// Action does something when it is chosen; Set is called with nil.
	Action Kind = "action"
	// Open leads to a screen of the feature's own, named by the slash command in Value.
	Open Kind = "open"
)

// Setting is one row.
type Setting struct {
	Key   string
	Label string
	// Help is a sentence or two, shown below the list while the row is chosen.
	Help     string
	Kind     Kind
	Value    any
	Options  []Option
	Min, Max float64
}

// Option is one answer of a Choice.
type Option struct {
	Value, Label, Note string
}

// Progress is how far an installation is. Done and Total are bytes, or steps where Unit says so;
// Total is 0 while it is not known.
type Progress struct {
	// Step is what happens now, such as "Downloading Chromium".
	Step  string `json:"step"`
	Done  int64  `json:"done"`
	Total int64  `json:"total"`
	Unit  string `json:"unit,omitempty"`
}

// Installer is a feature that has to be fetched.
//
// Install runs in a process of its own that outlives the terminal (see Installs), and may be run
// again after it was cut off at any point: what is half there must never look like Ready. Everything
// it downloads is checked against a digest that came with the program or a signature. It reports
// often enough for a bar that moves.
type Installer interface {
	Install(ctx context.Context, report func(Progress)) error
	Remove(ctx context.Context) error
}

// Call asks the engine one thing; result may be nil.
type Call func(ctx context.Context, method string, params map[string]any, result any) error

// Engined is a feature whose work the engine does, with keys the feature keeps.
type Engined interface {
	// Keys are what an engine is started with, by the names it knows them under.
	Keys() map[string]string
	// Attach hands over the way to the engine of the conversation, before anything is asked. Without it
	// the feature starts an engine of its own.
	Attach(call Call)
}

// ErrToFetch is what Set of an Installer gives for a value it has kept and that takes effect once
// Install has run again, such as another model. Whoever changes settings starts that installation.
var ErrToFetch = errors.New("it has to be downloaded first")

// Session is the conversation a toolbox belongs to.
type Session struct {
	// ID is its id, empty until the engine has opened it.
	ID                      func() string
	Cwd, ConfigDir, DataDir string
	// Outputs is the folder long results are kept in, Temp one for scratch files.
	Outputs, Temp string
	// Env are the variables the settings give the commands of the agent.
	Env map[string]string
	// Tether ends programs and deletes folders when this program dies without doing so. It may be nil.
	Tether *tether.Tether
	// Headless is a run with nobody to ask.
	Headless bool
	// Ephemeral is one of which nothing is to be kept.
	Ephemeral bool
	// Tell gives the model a fact the person did not type, such as a wait that ended. It begins a turn
	// when nothing runs, except in a headless run, which reads it only if it goes on by itself.
	Tell func(text string)
	// Turn gives the agent a prompt once nothing runs, as if the person had typed it, and waits for
	// the end of the turn that reads it. display is what the screen shows in place of the text. how is
	// completed, interrupted, failed or limit; leaving the conversation is an interruption.
	Turn func(ctx context.Context, text, display string) (how string, err error)
	// Reload makes the conversation take up skills and packages that were installed or removed.
	Reload func(ctx context.Context) error
	// Notice shows the person a line.
	Notice func(text string)
	Log    *slog.Logger
}

// Tooled is a feature that gives the agent tools.
type Tooled interface {
	// Tools are those of one conversation, nil while the feature is not ready: the model is never
	// offered a tool that can only fail. It starts nothing; the first call does.
	Tools(s Session) (Toolbox, error)
}

// Toolbox is the tools of a feature in one conversation.
//
// A tool whose spec is Deferred is announced to the model with the first line of its description and
// reached through CallTool, so it costs that line and not its whole schema, and may come and go while
// a conversation runs. That is the rule; a tool in the list needs a reason.
type Toolbox interface {
	Specs() []engine.ToolSpec
	// Prepare reads a call without doing anything: the permission rules judge what it returns, and Run
	// does it. Prepared.Call says what the rules need to know: ReadOnly for a tool that changes
	// nothing, Command for one that runs a command, Reads and Writes for files; a call with none of
	// them asks the person in every mode that asks. The error is for the model.
	Prepare(callID, name string, input map[string]any) (*hands.Prepared, error)
	// Close ends whatever the conversation started and nobody else uses.
	Close()
}

// Briefed is a Toolbox with something the model must know from the beginning: what it remembers, for
// instance. The text stands at the end of the system prompt, so every request carries it. It is asked
// for when a conversation opens and after a summary, and stays as it was in between: a change there
// would make the provider read the conversation anew. Empty is nothing to say.
type Briefed interface {
	Brief() string
}
