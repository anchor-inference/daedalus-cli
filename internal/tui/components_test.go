package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/anchor-inference/daedalus-cli/internal/components"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/feature/installs"
)

func componentsScreen(t *testing.T, width, height int, configure ...func(*Options)) (*harness, *FakeLocal) {
	t.Helper()
	h := newHarness(t, width, height, configure...)
	k := &FakeLocal{Fake: h.fake, stored: map[string]bool{}, components: sampleComponents()}
	h.m.backend = k
	h.typeText("/components")
	h.key("enter")
	return h, k
}

// events hands the screen what the fake has sent meanwhile.
func (h *harness) events() {
	h.t.Helper()
	for {
		select {
		case e := <-h.fake.events:
			h.apply(e)
		default:
			return
		}
	}
}

func (k *FakeLocal) is(id string) components.Component {
	for _, c := range k.components {
		if c.ID == id {
			return c
		}
	}
	return components.Component{}
}

func (k *FakeLocal) value(id, key string) any {
	for _, s := range k.is(id).Settings {
		if s.Key == key {
			return s.Value
		}
	}
	return nil
}

func TestComponentsFrames(t *testing.T) {
	h, k := componentsScreen(t, 110, 30)
	h.golden("components-list")
	h.key("down")
	h.golden("components-missing")
	h.key("enter", "enter")
	h.events()
	k.installAt("browser", 0.42)
	h.events()
	h.golden("components-installing")
	h.key("esc", "esc")
	h.golden("components-conversation")
	h.typeText("/components speech")
	h.key("enter", "enter", "down", "enter")
	h.golden("components-choice")
}

func TestAComponentIsInstalledFromTheScreen(t *testing.T) {
	h, k := componentsScreen(t, 110, 30)
	h.key("down", "enter")
	if k.is("browser").Installing() {
		t.Fatal("looking at it has installed it")
	}
	h.key("enter")
	h.events()
	h.contains("Cancel")
	k.installAt("browser", 0.5)
	h.events()
	h.contains("89.0 MB of 178.0 MB · 3.0 MB a second · about 29s left")
	h.key("enter")
	h.events()
	if k.is("browser").Install.State != installs.Cancelled {
		t.Fatal("it was not cancelled")
	}
	h.contains("Try again")
	h.key("enter")
	h.events()
	k.installed("browser")
	h.events()
	h.contains("Version 141")
	h.contains("Remove")

	h.key("end", "enter")
	h.contains("Remove Browser?")
	h.key("enter")
	if k.is("browser").State.Condition != feature.Ready {
		t.Fatal("a stray enter has removed it")
	}
	h.key("enter", "right", "enter")
	if k.is("browser").State.Condition != feature.Missing {
		t.Fatal("it was not removed")
	}
	h.contains("Install")
}

func TestAFailedInstallationSaysWhy(t *testing.T) {
	h, k := componentsScreen(t, 110, 30)
	_ = k.component("browser", func(c *components.Component) {
		c.Install = installs.Record{ID: "browser", State: installs.Failed, Error: "the disk is full", Log: "/home/you/browser.log"}
	})
	h.key("esc")
	h.typeText("/components browser")
	h.key("enter")
	h.contains("failed")
	h.contains("The last installation failed: the disk is full.")
	h.contains("/home/you/browser.log")
	h.contains("Try again")
}

func TestEveryKindOfSetting(t *testing.T) {
	h, k := componentsScreen(t, 110, 34)
	h.key("down", "down")
	h.key("space")
	if k.value("speech", feature.Enabled) != true {
		t.Fatal("space does not switch it")
	}
	h.contains("✔ on")
	h.key("enter", "down", "enter", "down", "enter")
	if k.value("speech", "language") != "en" {
		t.Fatal(k.value("speech", "language"))
	}
	h.key("down", "enter", "ctrl+u")
	h.typeText("400")
	h.key("enter")
	h.contains("A number from 5 to 300, please")
	h.key("ctrl+u")
	h.typeText("45")
	h.key("enter")
	if k.value("speech", "seconds") != 45.0 {
		t.Fatal(k.value("speech", "seconds"))
	}
	h.key("down", "enter")
	h.send(pasteMsg("Daedalus,\nIkaros"))
	h.key("esc")
	h.lacks("Ikaros")
	h.key("enter")
	h.typeText("Daedalus jk")
	h.key("enter")
	if k.value("speech", "words") != "Daedalus jk" {
		t.Fatal(k.value("speech", "words"))
	}

	h.key("down", "enter")
	h.typeText("sk-")
	h.send(pasteMsg("secret\n"))
	h.contains("9 characters, not shown")
	h.lacks("sk-")
	h.key("enter")
	h.contains("stored")
	h.lacks("secret")
	h.key("ctrl+d")
	h.contains("Forget the stored access key?")
	h.key("enter")
	if k.value("speech", "key") != true {
		t.Fatal("a stray enter has forgotten the key")
	}
	h.key("ctrl+d", "y")
	if k.value("speech", "key") != false {
		t.Fatal("the key is still there")
	}

	h.key("down", "enter")
	h.contains("No microphone answered")
	h.key("down", "enter")
	if _, open := h.m.dialog.(*componentsDialog); open || h.m.dialog == nil {
		t.Fatal("the feature's own screen did not open")
	}
}

func TestSwitchingTheServiceOffSaysWhatIsLost(t *testing.T) {
	h, k := componentsScreen(t, 110, 30)
	h.key("space")
	h.contains("Switch off Background service?")
	h.contains("schedules and waits that come due")
	h.contains("a goal that goes on")
	h.key("enter")
	if k.value(feature.Service, feature.Enabled) != true {
		t.Fatal("it is off")
	}
	h.key("space", "down", "enter")
	if k.value(feature.Service, feature.Enabled) != false {
		t.Fatal("it is still on")
	}
	h.key("space")
	if k.value(feature.Service, feature.Enabled) != true {
		t.Fatal("it is not on again")
	}
}

func TestComponentsWithTheMouse(t *testing.T) {
	h, k := componentsScreen(t, 110, 30)
	col := func(text string) int {
		row := h.m.drawn.screen[rowOf(t, h, text)]
		plain := ansi.Strip(row)
		return ansi.StringWidth(plain[:strings.Index(plain, text)])
	}
	clickAt(h, col("Dictation"), rowOf(t, h, "Dictation"))
	h.contains("Say the message instead")
	at := rowOf(t, h, "Language")
	h.send(tea.MouseMotionMsg{X: col("Language") + 1, Y: at})
	if !h.m.hover.hand || !strings.Contains(h.m.View().Content, "\x1b[4") {
		t.Fatal("the row does not show that it can be clicked")
	}
	for range 3 { // in one moment, which elsewhere selects a word
		x, y := col("Enabled")+1, rowOf(t, h, "Enabled")
		h.send(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
		h.send(tea.MouseReleaseMsg{X: x, Y: y, Button: tea.MouseLeft})
	}
	if k.value("speech", feature.Enabled) != true {
		t.Fatal("three clicks are not three")
	}
	clickAt(h, col("Language"), rowOf(t, h, "Language"))
	clickAt(h, col("German"), rowOf(t, h, "German"))
	if k.value("speech", "language") != "de" {
		t.Fatal(k.value("speech", "language"))
	}
	h.send(tea.MouseWheelMsg{X: 5, Y: 5, Button: tea.MouseWheelUp})
	h.contains("Install")
	clickAt(h, col("Install "), rowOf(t, h, "Install "))
	h.events()
	if !k.is("browser").Installing() {
		t.Fatal("the button does nothing")
	}
}

func TestComponentsInASmallWindow(t *testing.T) {
	h, _ := componentsScreen(t, 60, 18)
	h.golden("components-narrow-list")
	h.key("down", "down", "enter")
	h.golden("components-narrow-one")
	h.key("esc")
	h.contains("Background service")
	for _, size := range [][2]int{{40, 10}, {20, 6}, {76, 12}, {200, 60}} {
		h, _ := componentsScreen(t, size[0], size[1])
		h.key("down", "down", "enter", "end", "enter", "esc", "esc", "esc")
	}
}

func TestComponentsForAScreenReader(t *testing.T) {
	h, _ := componentsScreen(t, 100, 40, func(o *Options) { o.Store = &MemoryStore{Prefs: Prefs{ScreenReader: true}} })
	h.contains("Background service")
	h.contains("ready")
	h.lacks("Work that goes on")
	h.key("enter")
	h.contains("Work that goes on when dae is closed")
}
