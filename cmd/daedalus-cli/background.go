package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/agents"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/local"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/programs"
	"github.com/anchor-inference/daedalus-cli/internal/schedules"
	"github.com/anchor-inference/daedalus-cli/internal/service"
	"github.com/anchor-inference/daedalus-cli/internal/settings"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// background is the background service for the conversation that is open here. It implements
// tui.Background.
type background struct {
	client    *service.Client
	schedules *schedules.Feature
	local     *local.Backend
	// station lets other terminals look into the conversation, nil where it could not be opened.
	station *agents.Station
}

// newBackground finds the parts the conversation was opened with.
func newBackground(client *service.Client, all []feature.Feature, b *local.Backend) *background {
	bg := &background{client: client, local: b}
	for _, f := range all {
		if s, ok := f.(*schedules.Feature); ok {
			bg.schedules = s
			s.From(func() schedules.Made {
				model, effort := b.Choice()
				return schedules.Made{Model: model, Effort: effort, Mode: b.GuardName()}
			})
		}
	}
	return bg
}

// attach makes the conversation known to the service, which is started for it. On a build machine
// nothing is left behind: whoever wants the service there starts it.
func (bg *background) attach(ctx context.Context) {
	if os.Getenv("CI") != "" {
		return
	}
	log := logger()
	here := service.Terminal{News: bg.news, Take: bg.take}
	if bg.station != nil {
		here.Joined = bg.station.Report
	}
	bg.client.Attach(ctx, here, func(err error) {
		// The conversation works without it, and whatever needs it says what is wrong.
		log.Warn("no background service", "err", err)
	})
}

const more = " · /services has more"

// news is one line, whatever there is.
func (bg *background) news(all []service.News) {
	switch len(all) {
	case 0:
		return
	case 1:
		n := all[0]
		if n.See == agentsCommand {
			bg.local.Call(strings.TrimSpace(n.Title+" "+n.Text)+" · "+n.See, n.Bad)
			return
		}
		bg.local.Notify(n.Title+" "+n.Text+more, n.Bad)
		return
	}
	// The latest of each name: a schedule of every ten minutes has a night full of them.
	var names []string
	last, bad := map[string]service.News{}, map[string]int{}
	for _, n := range all {
		if _, seen := last[n.Title]; !seen {
			names = append(names, n.Title)
		}
		last[n.Title] = n
		if n.Bad {
			bad[n.Title]++
		}
	}
	const most = 4
	var parts []string
	for _, name := range names[:min(len(names), most)] {
		switch {
		case bad[name] > 1:
			parts = append(parts, fmt.Sprintf("%s failed %d times", name, bad[name]))
		case bad[name] == 1:
			parts = append(parts, name+" failed")
		default:
			parts = append(parts, name+" went well")
		}
	}
	if len(names) > most {
		parts = append(parts, fmt.Sprintf("%d more", len(names)-most))
	}
	bg.local.Notify("While no terminal was open: "+strings.Join(parts, ", ")+more, len(bad) > 0)
}

// take is what the service offers to the terminal a conversation is open in.
func (bg *background) take(method string, params json.RawMessage) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	switch method {
	case "schedule.due":
		var due schedules.Due
		if json.Unmarshal(params, &due) != nil || due.Session == "" || due.Session != bg.local.SessionID() {
			return false
		}
		if err := bg.local.Send(ctx, tui.Prompt{Text: due.Text, Display: due.Prompt, Mode: tui.SendQueue}); err != nil {
			return false
		}
		bg.local.Notify("The schedule "+due.Name+" is due.", false)
		return true
	case "program.ended":
		var told programs.Told
		if json.Unmarshal(params, &told) != nil || told.Session == "" || told.Session != bg.local.SessionID() {
			return false
		}
		text := told.Text
		if told.Last != "" {
			text += "\nThe end of its output:\n" + told.Last
		}
		bg.local.Tell(text)
		bg.local.Notify(strings.TrimSuffix(told.Text, ".")+" · /services has its output", told.Last != "")
		return true
	}
	return false
}

func (bg *background) Rows(ctx context.Context, page tui.BackgroundPage) ([]tui.BackgroundRow, error) {
	var rows []tui.BackgroundRow
	if page == tui.ProgramPage {
		all, err := programs.List(ctx, bg.client)
		for _, p := range all {
			about := ""
			if p.Port > 0 {
				about = fmt.Sprintf("http://localhost:%d", p.Port)
			}
			rows = append(rows, tui.BackgroundRow{Name: p.Name, About: about, Under: "$ " + p.Command, State: short(programs.Standing(p)), On: p.On(), Bad: p.State == programs.Failed || p.Well != nil && !*p.Well})
		}
		return rows, err
	}
	all, err := schedules.List(ctx, bg.client)
	for _, s := range all {
		rows = append(rows, tui.BackgroundRow{Name: s.Name, About: s.Words(), Under: s.Prompt, State: s.Standing(), On: s.On, Bad: s.Failures > 0})
	}
	return rows, err
}

// short leaves out of a program's state what its row says elsewhere.
func short(standing string) string {
	head, _, _ := strings.Cut(standing, ", http://")
	return head
}

func (bg *background) Detail(ctx context.Context, page tui.BackgroundPage, name string) (string, error) {
	if page == tui.ProgramPage {
		return programs.Log(ctx, bg.client, name, 1000)
	}
	all, err := schedules.List(ctx, bg.client)
	if err != nil {
		return "", err
	}
	for _, s := range all {
		if s.Name == name {
			return describe(s), nil
		}
	}
	return "", fmt.Errorf("there is no schedule %q", name)
}

// describe is a schedule with everything about it, its latest run at the end.
func describe(s schedules.Schedule) string {
	zone := cmp.Or(s.Zone, "the machine's clock")
	out := []string{s.Words() + " (" + zone + "), " + s.Standing(), "in " + s.Folder + ", permission mode " + s.Mode}
	if s.Model != "" {
		out[1] += ", " + s.Model
	}
	if !s.Late {
		out[1] += ", not made up for when missed"
	}
	out = append(out, "", s.Prompt)
	for _, r := range s.Runs {
		head := r.Began.Local().Format("2 January 15:04") + "  " + r.How
		if r.How == schedules.Given {
			head += " to the open conversation"
		}
		if took := r.Ended.Sub(r.Began).Round(time.Second); took > 0 {
			head += ", " + took.String()
		}
		if r.CostUSD > 0 {
			head += fmt.Sprintf(", $%.2f", r.CostUSD)
		}
		out = append(out, "", head)
		if r.Text != "" {
			out = append(out, "  "+strings.ReplaceAll(strings.TrimSpace(r.Text), "\n", "\n  "))
		}
		for _, what := range r.Refused {
			out = append(out, "  needed you for "+what)
		}
		if r.Session != "" && r.Session != s.Session {
			out = append(out, "  "+name()+" --resume "+r.Session)
		}
	}
	if len(s.Runs) == 0 {
		out = append(out, "", "It has not run yet.")
	}
	return strings.Join(out, "\n")
}

func (bg *background) Act(ctx context.Context, page tui.BackgroundPage, action tui.BackgroundAction, row tui.BackgroundRow) error {
	if page == tui.ProgramPage {
		_, err := programs.Change(ctx, bg.client, string(action), row.Name)
		return err
	}
	change, do := schedules.Change{Name: row.Name}, "run"
	switch action {
	case tui.BackgroundSwitch:
		on := !row.On
		change.On, do = &on, "change"
	case tui.BackgroundRemove:
		do = "cancel"
	}
	_, err := schedules.Alter(ctx, bg.client, do, change)
	return err
}

func (bg *background) Log(ctx context.Context) (string, error) {
	state, err := serviceState(ctx, bg.client)
	if err != nil {
		return "", err
	}
	return strings.Join(bg.client.LastLog(300), "\n") + "\n\n" + state, nil
}

func (bg *background) Schedule(ctx context.Context, text string) (answer, prompt string, err error) {
	if bg.schedules == nil {
		return "", "", errNoSchedules
	}
	if !bg.client.On() {
		return "", "", schedules.ErrNeedsService
	}
	words := strings.Fields(text)
	if _, n, err := schedules.Leading(words, time.Now(), time.Local); err != nil || n == len(words) {
		if bg.schedules.State(ctx).Condition != feature.Ready {
			return "", "", errNoSchedules
		}
		return "", "The person typed: /schedule " + text + "\nMake or change the schedule they mean with the Schedule tool, and say in one line what is scheduled now. If they did not say when or what, ask them.", nil
	}
	when, rest := splitWhen(text)
	s, err := bg.schedules.Add(ctx, schedules.Schedule{Prompt: rest, When: when, Late: true, Folder: bg.local.Cwd(), Session: bg.local.SessionID()})
	if err != nil {
		return "", "", err
	}
	return "Scheduled " + s.Line(), "", nil
}

var errNoSchedules = errors.New("schedules and loops are switched off among the components")

// splitWhen parts a text into the time it begins with and what follows, as it was written.
func splitWhen(text string) (when, rest string) {
	words := strings.Fields(text)
	_, n, err := schedules.Leading(words, time.Now(), time.Local)
	if err != nil {
		return "", text
	}
	rest = strings.TrimSpace(text)
	for _, w := range words[:n] {
		rest = strings.TrimSpace(strings.TrimPrefix(rest, w))
	}
	return strings.Join(words[:n], " "), rest
}

// loops reports whether a loop runs in the conversation.
func (bg *background) loops() bool {
	if bg.schedules == nil {
		return false
	}
	loops := bg.schedules.Loops()
	return loops != nil && loops.Current() != nil
}

func (bg *background) Loop(text string) (string, error) {
	var loops *schedules.Loops
	if bg.schedules != nil {
		loops = bg.schedules.Loops()
	}
	if loops == nil {
		return "", errNoSchedules
	}
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "":
		if l := loops.Current(); l != nil {
			return l.Line(), nil
		}
		return "No loop runs. /loop 5m look at the build repeats a prompt every five minutes; without a time the agent chooses when. --max 20 and --until \"the tests pass\" end it, and so does /loop stop.", nil
	case "stop", "end", "off":
		if loops.End("you stopped it") {
			return "The loop is stopped.", nil
		}
		return "No loop runs.", nil
	}
	l, err := schedules.ParseLoop(text)
	if err == nil {
		err = loops.Start(l)
	}
	if err != nil {
		return "", err
	}
	if l.Every > 0 {
		return "Repeating it. /loop says how it stands, /loop stop ends it.", nil
	}
	return "Repeating it at the agent's own pace. /loop says how it stands, /loop stop ends it.", nil
}

var _ tui.Background = (*background)(nil)

// askedMode reads a permission mode for a schedule. Without one it is the mode a conversation in the
// folder would begin with.
func askedMode(text, folder string) (string, error) {
	if text == "" {
		o, err := localOptions()
		if err != nil {
			return "", err
		}
		text = settings.Load(settings.Places{Cwd: folder, ConfigDir: o.ConfigDir, Home: o.Home, Trusted: o.State.Trusts(folder)}).Mode
	}
	if text == "" {
		return permission.Auto.String(), nil
	}
	m, err := permission.ParseMode(text, false)
	return m.String(), err
}
