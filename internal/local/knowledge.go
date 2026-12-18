package local

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/memory"
	"github.com/anchor-inference/daedalus-cli/internal/secrets"
	"github.com/anchor-inference/daedalus-cli/internal/settings"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// What /memory and /secrets show and change. The agent hears of a change with the person's next
// prompt: what it was told at the beginning stays as it was, because a change there would make the
// provider read the whole conversation anew.

func (b *Backend) facts() *memory.Store {
	return memory.Open(b.opt.ConfigDir, b.opt.DataDir, b.opt.Cwd)
}

func (b *Backend) memoryOn() bool { return feature.Config{Dir: b.opt.ConfigDir}.On(memory.ID, true) }

// Memory is what is remembered, about the person and of this project.
func (b *Backend) Memory(ctx context.Context) (tui.Memory, error) {
	store := b.facts()
	out := tui.Memory{On: b.memoryOn(), OnHere: !memory.OffFor(b.opt.DataDir, b.SessionID()), Own: store.Folder(memory.Everywhere), Project: store.Folder(memory.Project)}
	titles := map[string]string{}
	// The titles are a comfort; without them the facts are shown all the same.
	if all, err := b.AllSessions(ctx, 1000); err == nil {
		for _, s := range all {
			titles[s.ID] = orElse(s.Title, s.LastPrompt)
		}
	}
	for _, scope := range []memory.Scope{memory.Everywhere, memory.Project} {
		list, err := store.List(scope)
		if err != nil {
			return out, err
		}
		for _, f := range list {
			out.Facts = append(out.Facts, tui.Fact{Name: f.Name, Description: f.Description, Kind: f.Kind, Text: f.Text, Project: scope == memory.Project, Updated: f.Updated, From: titles[f.Conversation], Path: f.Path})
		}
	}
	if last, ok := store.Deleted(); ok {
		out.Forgotten = last.Name
	}
	return out, nil
}

// memoryNote tells the agent of a change, if it knows of its memory at all.
func (b *Backend) memoryNote(text string) {
	if b.memoryOn() && !memory.OffFor(b.opt.DataDir, b.SessionID()) {
		b.note("The person changed your memory", text)
	}
}

func scopeOf(f tui.Fact) memory.Scope {
	if f.Project {
		return memory.Project
	}
	return memory.Everywhere
}

// FactEdited tells the agent what a fact says now.
func (b *Backend) FactEdited(_ context.Context, f tui.Fact) error {
	now, ok := b.facts().Find(f.Name, scopeOf(f))
	if !ok {
		b.memoryNote("The fact " + f.Name + " is gone.")
		return nil
	}
	if now.Text != f.Text || now.Description != f.Description {
		b.memoryNote("The fact " + f.Name + " says now: " + now.Description + "\n\n" + now.Text)
	}
	return nil
}

// ForgetFact deletes one, so that RestoreFact can bring it back.
func (b *Backend) ForgetFact(_ context.Context, f tui.Fact) error {
	err := b.facts().Delete(memory.Fact{Scope: scopeOf(f), Name: f.Name, Path: f.Path})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	b.memoryNote("The fact " + f.Name + " was deleted: it is wrong, or no longer wanted.")
	return nil
}

// RestoreFact brings back what was deleted last.
func (b *Backend) RestoreFact(context.Context) (string, error) {
	f, err := b.facts().Undo()
	if err != nil {
		return "", err
	}
	b.memoryNote("The fact " + f.Name + " is there again: " + f.Description)
	return f.Name, nil
}

// SwitchMemory turns it on or off, and gives the open conversation its tools or takes them away.
func (b *Backend) SwitchMemory(ctx context.Context, on, always bool) error {
	var err error
	if always {
		err = feature.Config{Dir: b.opt.ConfigDir}.Set(memory.ID, feature.Enabled, on)
	} else {
		err = memory.Switch(b.opt.DataDir, b.SessionID(), on)
	}
	if err != nil {
		return err
	}
	err = b.FeaturesChanged(ctx)
	if on && engine.Reason(err) == engine.ReasonInvalid {
		// It began without any tool outside the list, and the list holds still.
		b.emit(tui.Notice{Level: tui.NoticeInfo, Text: "Memory is on. This conversation began without it; the next one has it."})
		return nil
	}
	return err
}

// Secrets are all there are, with their names alone.
func (b *Backend) Secrets(context.Context) ([]tui.SecretInfo, error) {
	list, err := b.opt.Secrets.List()
	if err != nil {
		return nil, err
	}
	here := settings.Repository(b.opt.Cwd)
	out := make([]tui.SecretInfo, 0, len(list))
	for _, s := range list {
		out = append(out, tui.SecretInfo{Name: s.Name, Description: s.Description, Variable: s.Variable(), Folder: s.Folder, Here: s.Folder == here, Updated: s.Updated})
	}
	return out, nil
}

func secretOf(b *Backend, s tui.SecretInfo) secrets.Secret {
	if s.Here {
		s.Folder = settings.Repository(b.opt.Cwd)
	}
	return secrets.Secret{Name: s.Name, Description: s.Description, Folder: s.Folder}
}

// SetSecret keeps one, and tells the agent what it can use.
func (b *Backend) SetSecret(_ context.Context, info tui.SecretInfo, value string) error {
	if b.opt.Secrets == nil {
		return errors.New("no secrets can be kept here")
	}
	if _, err := b.opt.Secrets.Set(secretOf(b, info), value); err != nil {
		return err
	}
	list, err := b.opt.Secrets.For(b.opt.Cwd)
	if err != nil {
		return err
	}
	if text := secrets.Note(list); text != "" {
		b.note("The person changed the secrets", strings.TrimPrefix(text, "# Secrets\n\n"))
	}
	return nil
}

// RemoveSecret deletes one.
func (b *Backend) RemoveSecret(_ context.Context, info tui.SecretInfo) error {
	if b.opt.Secrets == nil {
		return errors.New("no secrets are kept here")
	}
	s := secretOf(b, info)
	if err := b.opt.Secrets.Remove(s); err != nil {
		return err
	}
	b.note("The person changed the secrets", "$"+s.Variable()+" is no longer there.")
	return nil
}
