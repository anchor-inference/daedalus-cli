package tui

import (
	"context"
	"strings"
	"testing"
)

func TestASkillIsInstalled(t *testing.T) {
	h := newHarness(t, 100, 34)
	h.typeText("/skills")
	h.key("enter", "i")
	h.typeText("someone/skills/changelog")
	h.golden("skills-install")
	h.key("enter")
	h.golden("skills-offer")
	h.key("enter")
	h.contains("Skills")
	h.contains("Installed changelog")
	h.contains("house-style")
	h.key("i", "esc")
	h.contains("i install")
	h.key("esc")
	h.lacks("i install")
}

func TestAPackageIsChosenInstalledSwitchedOffAndRemoved(t *testing.T) {
	h := newHarness(t, 100, 34)
	h.typeText("/packages")
	h.key("enter")
	h.contains("None yet")
	h.key("i")
	h.typeText("someone/packages")
	h.key("enter")
	h.contains("checks")
	h.contains("diagrams")
	h.key("enter")
	h.golden("packages-offer")
	h.key("esc")
	h.contains("None yet")
	h.key("i")
	h.typeText("someone/packages")
	h.key("enter", "enter", "enter")
	h.golden("packages")
	h.key("space")
	h.contains("off")
	h.key("u")
	h.contains("checks is there, in its newest version")
	h.key("d")
	h.contains("Remove checks?")
	h.contains("with whatever it has kept")
	h.key("enter")
	h.contains("None yet")
	h.contains("Removed checks")
}

// What a publisher writes is shown, and must not steer the terminal.
type hostile struct{ *Fake }

func (hostile) Offer(context.Context, Extension, string, string) (Offer, error) {
	return Offer{Name: "x\x1b]0;title\x07", Asks: true, Summary: "x: harmless\x1b[2J\x1b[1;1Hnothing runs", Text: "a\rb\u202e"}, nil
}

func TestWhatIsOfferedCannotWriteToTheTerminal(t *testing.T) {
	h := newHarness(t, 100, 34)
	h.m.backend = hostile{h.fake}
	h.typeText("/skills")
	h.key("enter", "i", "x", "enter")
	h.contains("harmless")
	for _, bad := range []string{"\x1b]0;", "\x1b[2J", "\x1b[1;1H", "\u202e"} {
		if strings.Contains(strings.Join(h.m.dialog.view(h.m), "\n"), bad) {
			t.Errorf("%q came through", bad)
		}
	}
}
