package local

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/packages"
	"github.com/anchor-inference/daedalus-cli/internal/skills"
	"github.com/anchor-inference/daedalus-cli/internal/sources"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// extensions is what the person installs while a conversation is open.
type extensions struct {
	skills   skills.Store
	packages packages.Store
	// The offer that waits for the person, of one kind or the other.
	skill *skills.Offer
	pack  *packages.Offer
}

// reload makes the open conversation take up what was installed, changed or removed.
func (b *Backend) reload(ctx context.Context) error {
	return b.call(ctx, "extensions.reload", nil, nil)
}

// SkillInfos joins what the engine says of the skills with where they came from.
func SkillInfos(store skills.Store, found []engine.SkillInfo) []tui.SkillInfo {
	out := make([]tui.SkillInfo, 0, len(found))
	for _, s := range found {
		info := tui.SkillInfo{Name: s.Name, Description: s.Description, Scope: s.Scope, Source: s.Path, Enabled: s.Enabled, Typed: s.Typed, Package: s.Package}
		if s.Package != "" {
			info.From = "the package " + s.Package
		} else if kept, ok := store.Look(s.Path); ok {
			info.From, info.Edited, info.Updates, info.Removes = kept.From, kept.Changed, kept.Updates, true
			if kept.Version != "" {
				info.From += " (" + kept.Version + ")"
			}
		}
		out = append(out, info)
	}
	return out
}

func (b *Backend) Skills(ctx context.Context) ([]tui.SkillInfo, error) {
	var found struct {
		Skills []engine.SkillInfo `json:"skills"`
	}
	if err := b.call(ctx, "skills.list", nil, &found); err != nil {
		return nil, err
	}
	return SkillInfos(b.extend.skills, found.Skills), nil
}

func (b *Backend) EnableSkill(ctx context.Context, name string, enabled bool) error {
	return b.call(ctx, "skills.set_enabled", map[string]any{"name": name, "enabled": enabled}, nil)
}

// PackageInfo is an installed package as the screen and the command line show it.
func PackageInfo(p *packages.Package) tui.PackageInfo {
	from := p.Source.String()
	if p.Plugin != "" && p.Plugin != p.Name {
		from += ", " + p.Plugin
	}
	return tui.PackageInfo{Name: p.Name, Description: p.Description, Version: p.Ref(), From: from, Contents: p.Contents(), Runs: p.Runs(),
		Settings: p.Settings, Unused: p.Unused, Enabled: p.Enabled}
}

func (b *Backend) Packages(context.Context) ([]tui.PackageInfo, error) {
	found, err := b.extend.packages.List()
	out := make([]tui.PackageInfo, 0, len(found))
	for _, p := range found {
		out = append(out, PackageInfo(p))
	}
	return out, err
}

func (b *Backend) EnablePackage(ctx context.Context, name string, enabled bool) error {
	if err := b.extend.packages.Enable(ctx, name, enabled); err != nil {
		return err
	}
	return b.reload(ctx)
}

// Offer fetches a skill or a package and says what it is.
func (b *Backend) Offer(ctx context.Context, kind tui.Extension, text, name string) (tui.Offer, error) {
	home := b.opt.Home
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if kind == tui.SkillExtension && skills.Bundled(text) {
		// It is the program's own, so there is nothing to ask about.
		if err := b.extend.skills.Restore(ctx, text); err != nil {
			return tui.Offer{}, err
		}
		return tui.Offer{Name: text, Nothing: true}, b.reload(ctx)
	}
	source, err := sources.Parse(text, b.opt.Cwd, home)
	if err != nil {
		return tui.Offer{}, err
	}
	if kind == tui.SkillExtension {
		o, err := b.extend.skills.Fetch(ctx, source)
		if several, ok := errors.AsType[skills.Several](err); ok {
			out := tui.Offer{}
			for _, path := range several.Paths {
				one := source
				one.Path = path
				place := one.String()
				if one.Kind == sources.Folder {
					place = filepath.Join(one.Where, filepath.FromSlash(path))
				}
				out.Choices = append(out.Choices, tui.OfferChoice{Label: filepath.Base(path), Detail: path, Source: place})
			}
			return out, nil
		}
		if o != nil && o.Same() {
			o.Close()
			return tui.Offer{Name: o.Name, Nothing: true}, nil
		}
		return asked(b.hold(o, nil, err))
	}
	var names []string
	if name != "" {
		names = []string{name}
	}
	offers, err := b.extend.packages.Fetch(ctx, source, names)
	if several, ok := errors.AsType[packages.Several](err); ok {
		out := tui.Offer{}
		for _, l := range several.Found {
			out.Choices = append(out.Choices, tui.OfferChoice{Label: l.Name, Detail: l.Description, Source: text, Name: l.Name})
		}
		return out, nil
	}
	if err != nil {
		return tui.Offer{}, err
	}
	if offers[0].Same() {
		packages.CloseAll(offers)
		return tui.Offer{Name: offers[0].Name, Nothing: true}, nil
	}
	return asked(b.hold(nil, offers[0], nil))
}

// asked marks an offer of something that was not there before: a person looks at it in any case.
func asked(o tui.Offer, err error) (tui.Offer, error) {
	o.Asks = err == nil
	return o, err
}

// OfferUpdate fetches an installed one again.
func (b *Backend) OfferUpdate(ctx context.Context, kind tui.Extension, name string) (tui.Offer, error) {
	if kind == tui.SkillExtension {
		folder, err := b.skillFolder(ctx, name)
		if err != nil {
			return tui.Offer{}, err
		}
		o, err := b.extend.skills.Update(ctx, folder)
		if o == nil && err == nil {
			return tui.Offer{Name: name, Nothing: true}, nil
		}
		return b.hold(o, nil, err)
	}
	o, err := b.extend.packages.Update(ctx, name)
	if o == nil && err == nil {
		return tui.Offer{Name: name, Nothing: true}, nil
	}
	return b.hold(nil, o, err)
}

// hold keeps an offer until it is answered, in the place of the one before.
func (b *Backend) hold(skill *skills.Offer, pack *packages.Offer, err error) (tui.Offer, error) {
	if err != nil {
		return tui.Offer{}, err
	}
	b.mu.Lock()
	b.extend.skill.Close()
	b.extend.pack.Close()
	b.extend.skill, b.extend.pack = skill, pack
	closed := b.closed
	b.mu.Unlock()
	if closed {
		skill.Close()
		pack.Close()
		return tui.Offer{}, errors.New("this is closed")
	}
	if skill != nil {
		return tui.Offer{Name: skill.Name, Summary: skill.Summary(), Text: skill.Text, Asks: skill.Changed || skill.Asks()}, nil
	}
	return tui.Offer{Name: pack.Name, Summary: pack.Summary(), Asks: len(pack.New()) > 0}, nil
}

// TakeOffer installs what was offered last.
func (b *Backend) TakeOffer(ctx context.Context) error {
	b.mu.Lock()
	skill, pack := b.extend.skill, b.extend.pack
	b.mu.Unlock()
	var err error
	switch {
	case skill != nil:
		err = b.extend.skills.Put(ctx, skill)
	case pack != nil:
		err = b.extend.packages.Install(ctx, pack)
	default:
		err = errors.New("there is nothing to install")
	}
	if err != nil {
		return err
	}
	b.mu.Lock()
	b.extend.skill, b.extend.pack = nil, nil
	b.mu.Unlock()
	skill.Close()
	pack.Close()
	return b.reload(ctx)
}

// skillFolder is the folder of one of the person's skills. A skill goes by its front matter, and that
// may say another name.
func (b *Backend) skillFolder(ctx context.Context, name string) (string, error) {
	found, err := b.Skills(ctx)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(found, func(s tui.SkillInfo) bool { return s.Name == name && s.Removes })
	if i < 0 {
		return "", fmt.Errorf("there is no skill %s among yours", name)
	}
	return filepath.Base(filepath.Dir(found[i].Source)), nil
}

// Remove deletes an installed skill or package.
func (b *Backend) Remove(ctx context.Context, kind tui.Extension, name string) error {
	if kind == tui.PackageExtension {
		if err := b.extend.packages.Remove(ctx, name); err != nil {
			return err
		}
		return b.reload(ctx)
	}
	folder, err := b.skillFolder(ctx, name)
	if err != nil {
		return err
	}
	if err := b.extend.skills.Remove(ctx, folder); err != nil {
		return err
	}
	return b.reload(ctx)
}
