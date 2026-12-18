package schedules

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/hands"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/service"
)

// ID is the schedules among the features.
const ID = "schedules"

// Feature is their row of the components screen, and what gives the agent its tools.
type Feature struct {
	client *service.Client
	config feature.Config

	mu   sync.Mutex
	made func() Made
	box  *toolbox
}

// New makes it.
func New(client *service.Client, configDir string) *Feature {
	return &Feature{client: client, config: feature.Config{Dir: configDir}}
}

// Made is what a schedule takes from the conversation it is made in.
type Made struct{ Model, Effort, Mode string }

// From says where that is asked. Without it a schedule runs with the model of the settings, in auto.
func (f *Feature) From(made func() Made) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.made = made
}

// Loops are those of the open conversation, nil when there is none or the feature is off.
func (f *Feature) Loops() *Loops {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.box == nil {
		return nil
	}
	return f.box.loops
}

func (*Feature) Info() feature.Info {
	return feature.Info{ID: ID, Title: "Schedules and loops",
		Summary: "Prompts that run at a set time or again and again",
		Description: "A schedule is a prompt with a time: every morning, every two hours, once on Friday. When it is due and its conversation is open, the agent gets it there; " +
			"otherwise it runs in the background with the permission mode it was made with, and the next dae you open says how it went. What would need your approval is refused then.\n\n" +
			"A loop repeats a prompt in the open conversation, every few minutes or at the agent's own pace, and ends with it.\n\n" +
			"Every run costs what a message of yours costs.",
		Background: "your schedules: nothing runs by itself until the service is back. Loops go on"}
}

func (f *Feature) State(context.Context) feature.State {
	switch {
	case !f.config.On(ID, true):
		return feature.State{Condition: feature.Off, Text: "switched off"}
	case !f.client.On():
		return feature.State{Condition: feature.Ready, Text: "loops only: schedules need the background service, which is switched off"}
	}
	return feature.State{Condition: feature.Ready}
}

func (f *Feature) Settings(context.Context) []feature.Setting {
	return []feature.Setting{
		{Key: feature.Enabled, Label: "Let the agent schedule prompts", Kind: feature.Toggle, Value: f.config.On(ID, true), Help: "Switched off, the agent has no tools for them. The schedules there are go on until you cancel them."},
		{Key: "open", Label: "What is scheduled", Kind: feature.Open, Value: "/schedule"},
	}
}

func (f *Feature) Set(_ context.Context, key string, value any) error {
	on, ok := value.(bool)
	if key != feature.Enabled || !ok {
		return fmt.Errorf("the schedules have no setting %s = %v", key, value)
	}
	return f.config.Set(ID, feature.Enabled, on)
}

func (f *Feature) Tools(s feature.Session) (feature.Toolbox, error) {
	box := &toolbox{feature: f, session: s, loops: newLoops(s)}
	f.mu.Lock()
	f.box = box
	f.mu.Unlock()
	return box, nil
}

type toolbox struct {
	feature *Feature
	session feature.Session
	loops   *Loops
}

func (t *toolbox) Close() {
	t.loops.close()
	t.feature.mu.Lock()
	defer t.feature.mu.Unlock()
	if t.feature.box == t {
		t.feature.box = nil
	}
}

func (t *toolbox) Specs() []engine.ToolSpec {
	text := func(description string) map[string]any {
		return map[string]any{"type": "string", "description": description}
	}
	number := func(description string) map[string]any {
		return map[string]any{"type": "integer", "description": description}
	}
	yesNo := func(description string) map[string]any {
		return map[string]any{"type": "boolean", "description": description}
	}
	action := func(description string, names ...string) map[string]any {
		return map[string]any{"type": "string", "enum": names, "description": description}
	}
	specs := []engine.ToolSpec{{
		Name: "Schedule", Deferred: true,
		Description: "Run a prompt at a set time, once or regularly, also while no terminal is open: create, list, change, cancel.\n" +
			"When it is due the prompt comes into this conversation, which goes on in the background if nobody has it open. Then nobody can approve anything: what the permission mode does not allow by itself is refused. " +
			"Write the prompt so that it can be followed without the talk around it. To wait for something in this conversation use Loop, or Bash in the background.",
		InputSchema: map[string]any{"type": "object", "required": []string{"action"}, "properties": map[string]any{
			"action": action("", "create", "list", "change", "cancel"),
			"name":   text("A short name, such as nightly-tests"),
			"prompt": text("What to do when it is due"),
			"when":   text("On the person's clock: " + Forms),
			"zone":   text("Another time zone than the person's, such as Europe/Berlin"),
			"late":   yesNo("Run a moment that was missed, with the machine off or asleep, once as soon as possible (default true)"),
			"alone":  yesNo("create: every run is a conversation of its own, not this one"),
			"on":     yesNo("change: switch it off, or on again"),
		}},
	}}
	if t.session.Headless {
		return specs // no turn begins by itself there, so a loop has no second pass
	}
	return append(specs, engine.ToolSpec{
		Name: "Loop", Deferred: true,
		Description: "Repeat a prompt in this conversation, on an interval or at your own pace, until a condition is met: start, next, stop.\n" +
			"For watching and working on something over time. It ends with the terminal; what must go on without one is for Schedule. The first pass begins when this turn ends.",
		InputSchema: map[string]any{"type": "object", "required": []string{"action"}, "properties": map[string]any{
			"action": action("next plans the pass after this one, in a loop at your own pace", "start", "next", "stop"),
			"prompt": text("start: what to do in every pass"),
			"every":  text("start: the interval, such as 5m. Left out, you say at the end of each pass when the next one is"),
			"until":  text("start: the condition it ends on"),
			"max":    number(fmt.Sprintf("start: at most this many passes (default %d)", mostPasses)),
			"in":     text("next: the time until it, such as 10m"),
			"reason": text("stop: why, for the person"),
		}},
	})
}

func (t *toolbox) Prepare(_, name string, input map[string]any) (*hands.Prepared, error) {
	str := func(key string) string { s, _ := input[key].(string); return strings.TrimSpace(s) }
	if name == "Loop" {
		return t.prepareLoop(str, input)
	}
	who, action := str("name"), str("action")
	if who == "" && action != "list" && action != "create" {
		return nil, errors.New("name says which schedule")
	}
	does := func(text string, call permission.Call, run func(ctx context.Context) (string, error)) (*hands.Prepared, error) {
		return &hands.Prepared{Call: call, Text: text, Run: func(ctx context.Context) hands.Result {
			text, err := run(ctx)
			if err != nil {
				return hands.Result{Text: err.Error(), IsError: true}
			}
			return hands.Result{Text: text}
		}}, nil
	}
	switch action {
	case "list":
		return does("list the schedules", permission.Call{ReadOnly: true}, func(ctx context.Context) (string, error) {
			all, err := List(ctx, t.feature.client)
			if err != nil {
				return "", err
			}
			if len(all) == 0 {
				return "Nothing is scheduled.", nil
			}
			var lines []string
			for _, s := range all {
				lines = append(lines, s.Line()+"\n  "+cutTo(strings.Join(strings.Fields(s.Prompt), " "), 200))
			}
			return strings.Join(lines, "\n"), nil
		})
	case "create":
		if t.session.Headless {
			return nil, errors.New("a run with nobody there makes no schedules: say in your answer what should be scheduled")
		}
		s := Schedule{Name: who, Prompt: str("prompt"), When: str("when"), Zone: str("zone"), Late: true, Folder: t.session.Cwd, Session: t.session.ID()}
		if late, ok := input["late"].(bool); ok {
			s.Late = late
		}
		if alone, _ := input["alone"].(bool); alone {
			s.Session = ""
		}
		return does(fmt.Sprintf("%s: %s", s.When, s.Prompt), permission.Call{}, func(ctx context.Context) (string, error) {
			kept, err := t.feature.Add(ctx, s)
			if err != nil {
				return "", err
			}
			return "Scheduled. " + kept.Line() + "\nThe person sees it with /schedule.", nil
		})
	case "change", "cancel":
		c := Change{Name: who}
		for key, to := range map[string]**string{"prompt": &c.Prompt, "when": &c.When} {
			if s := str(key); s != "" {
				*to = &s
			}
		}
		for key, to := range map[string]**bool{"late": &c.Late, "on": &c.On} {
			if b, ok := input[key].(bool); ok {
				*to = &b
			}
		}
		if c.Prompt != nil {
			c.Mode = t.feature.now().Mode
		}
		call, text := permission.Call{}, action+" "+who
		if c.Prompt != nil {
			text += ": " + *c.Prompt
		}
		if all, err := List(context.Background(), t.feature.client); err == nil {
			// What was made elsewhere runs elsewhere, with what is there.
			if i := slices.IndexFunc(all, func(s Schedule) bool { return s.Name == who && s.Folder != t.session.Cwd }); i >= 0 {
				call.Confirm = "this schedule belongs to another folder, " + all[i].Folder
			}
		}
		return does(text, call, func(ctx context.Context) (string, error) {
			s, err := Alter(ctx, t.feature.client, action, c)
			if err != nil {
				return "", err
			}
			if action == "cancel" {
				return s.Name + " is cancelled.", nil
			}
			return s.Line(), nil
		})
	}
	return nil, fmt.Errorf("there is no action %q: use create, list, change or cancel", action)
}

func (t *toolbox) prepareLoop(str func(string) string, input map[string]any) (*hands.Prepared, error) {
	// The loop only says again what the conversation may do anyway.
	done := func(text, answer string, do func() error) (*hands.Prepared, error) {
		// It begins turns of the conversation, which a subagent has no say in.
		return &hands.Prepared{Call: permission.Call{ReadOnly: true}, Text: text, MainOnly: true, Run: func(context.Context) hands.Result {
			if err := do(); err != nil {
				return hands.Result{Text: err.Error(), IsError: true}
			}
			return hands.Result{Text: answer}
		}}, nil
	}
	every := func(key string) (time.Duration, error) {
		if str(key) == "" {
			return 0, nil
		}
		words := strings.Fields(strings.ToLower(str(key)))
		d, n, ok := distanceAt(words)
		if !ok || n != len(words) {
			return 0, fmt.Errorf("%s is a time such as 30s, 5m or 2h", key)
		}
		return d, nil
	}
	switch action := str("action"); action {
	case "start":
		d, err := every("every")
		if err != nil {
			return nil, err
		}
		most, _ := input["max"].(float64)
		l := Loop{Prompt: str("prompt"), Until: str("until"), Every: d, Max: int(most)}
		return done("start: "+l.Prompt, "The loop begins when this turn ends. End the turn now.", func() error { return t.loops.Start(l) })
	case "next":
		d, err := every("in")
		if err != nil {
			return nil, err
		}
		if d == 0 {
			return nil, errors.New("in says when the next pass is, such as 10m")
		}
		return done("the next pass is in "+span(d), "Planned. End the turn when this pass is done.", func() error { return t.loops.Plan(d) })
	case "stop":
		why := str("reason")
		if why == "" {
			why = "the agent ended it"
		}
		return done("stop: "+why, "The loop ends with this turn.", func() error {
			if !t.loops.End(why) {
				return errors.New("no loop runs")
			}
			return nil
		})
	default:
		return nil, fmt.Errorf("there is no action %q: use start, next or stop", action)
	}
}

// ErrNeedsService is said where a schedule is made with the service switched off.
var ErrNeedsService = errors.New("a schedule needs the background service, which is switched off: nothing would run it. `dae service enable` switches it on")

// Add makes a schedule with what the open conversation has.
func (f *Feature) Add(ctx context.Context, s Schedule) (Schedule, error) {
	m := f.now()
	s.Model, s.Effort, s.Mode = m.Model, m.Effort, m.Mode
	return Add(ctx, f.client, s)
}

// now is what the open conversation has at this moment.
func (f *Feature) now() Made {
	f.mu.Lock()
	made := f.made
	f.mu.Unlock()
	if made == nil {
		return Made{}
	}
	return made()
}

var notName = regexp.MustCompile(`[^A-Za-z0-9]+`)

// Add makes a schedule. What was left out is filled in: the name from the prompt, the zone and the
// PATH from here, and auto as the mode.
func Add(ctx context.Context, c *service.Client, s Schedule) (Schedule, error) {
	if !c.On() {
		return s, ErrNeedsService
	}
	if s.Zone == "" {
		s.Zone = LocalZone()
	}
	if s.Mode == "" {
		s.Mode = permission.Auto.String()
	}
	s.Path = os.Getenv("PATH")
	named := s.Name != ""
	if !named {
		words := strings.Fields(notName.ReplaceAllString(strings.ToLower(s.Prompt), " "))
		for _, w := range words[:min(len(words), 4)] {
			if next := strings.Trim(s.Name+"-"+w, "-"); len(next) <= 30 {
				s.Name = next
			}
		}
		if s.Name == "" {
			s.Name = "schedule"
		}
	}
	base := s.Name
	for n := 2; ; n++ {
		var kept Schedule
		err := c.Call(ctx, "schedules.add", s, &kept)
		if err != nil && !named && n < 20 && strings.HasPrefix(err.Error(), "there is a schedule") {
			s.Name = fmt.Sprintf("%s-%d", base, n)
			continue
		}
		return kept, err
	}
}

// List are the schedules there are, also while the service does not run.
func List(ctx context.Context, c *service.Client) ([]Schedule, error) {
	var all []Schedule
	err := c.Ask(ctx, "schedules.list", nil, &all)
	if errors.Is(err, service.ErrNotRunning) {
		err = c.Place.Load(file, &all)
	}
	return all, err
}

// Alter changes, cancels or runs one now.
func Alter(ctx context.Context, c *service.Client, action string, change Change) (Schedule, error) {
	var s Schedule
	err := c.Call(ctx, "schedules."+action, change, &s)
	return s, err
}

// Line says what a schedule is and how it stands.
func (s *Schedule) Line() string { return s.Name + ": " + s.Words() + ", " + s.Standing() }

// Standing is its state in a few words.
func (s *Schedule) Standing() string {
	switch {
	case s.Now != nil:
		return "running since " + said(s.Now.Began)
	case s.On:
		text := "next " + said(s.Next)
		if s.Zone != "" && s.Zone != LocalZone() {
			text += " here"
		}
		if n := len(s.Runs); n > 0 && s.Runs[n-1].How != Given {
			text += ", last " + s.Runs[n-1].How
		}
		return text
	case s.Off == over:
		if n := len(s.Runs); n > 0 {
			return s.Runs[n-1].How + " " + said(s.Runs[n-1].Due)
		}
	}
	return strings.TrimSuffix("switched off: "+s.Off, ": ")
}
