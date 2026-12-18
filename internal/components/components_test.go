package components

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/feature/featuretest"
	"github.com/anchor-inference/daedalus-cli/internal/feature/installs"
)

func keeper(t *testing.T) (*Keeper, feature.Config) {
	dir := t.TempDir()
	c := feature.Config{Dir: dir}
	return New(featuretest.All(dir, dir), c, installs.New(filepath.Join(dir, "installs"), nil, nil)), c
}

func TestComponentsAsTheyAre(t *testing.T) {
	k, _ := keeper(t)
	all := k.All(t.Context())
	var got []string
	for _, c := range all {
		on, switched := c.Switch()
		got = append(got, c.ID+" "+string(c.State.Condition)+" "+Show(on)+" "+Show(switched)+" "+Show(c.Installable))
	}
	want := []string{"service ready on on off", "browser missing off off on", "speech off off on off", "desktop unavailable off off off"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%q", got)
	}
	if _, err := k.One(t.Context(), "browsr"); err == nil || !strings.Contains(err.Error(), "browser") {
		t.Fatal(err)
	}
	if err := k.Install(t.Context(), "service"); err == nil {
		t.Fatal("a part of dae was installed")
	}
}

func TestWhatIsLostWithoutTheService(t *testing.T) {
	k, _ := keeper(t)
	if got := k.Loss(feature.Service, feature.Enabled, false); !reflect.DeepEqual(got, []string{"dictation while another window is in front"}) {
		t.Fatalf("%q", got)
	}
	if k.Loss(feature.Service, feature.Enabled, true) != nil || k.Loss("speech", feature.Enabled, false) != nil {
		t.Fatal("something is lost that is not")
	}
}

func TestStandardSettings(t *testing.T) {
	k, c := keeper(t)
	if err := k.Standard(t.Context()); err != nil {
		t.Fatal(err)
	}
	var on bool
	if c.Get(feature.Service, feature.Enabled, &on) {
		t.Fatal("a default was written down")
	}
	for id, v := range map[string]bool{feature.Service: false, "speech": true} {
		if err := k.Set(t.Context(), id, feature.Enabled, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := k.Standard(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !c.On(feature.Service, false) || c.On("speech", true) {
		t.Fatal("the switches are not back")
	}
}

func TestRead(t *testing.T) {
	number := feature.Setting{Kind: feature.Number, Min: 5, Max: 300}
	choice := feature.Setting{Kind: feature.Choice, Options: []feature.Option{{Value: "auto", Label: "Automatic"}, {Value: "en"}}}
	for _, c := range []struct {
		s    feature.Setting
		text string
		want any
	}{
		{feature.Setting{Kind: feature.Toggle}, " ON", true},
		{feature.Setting{Kind: feature.Toggle}, "no", false},
		{feature.Setting{Kind: feature.Toggle}, "perhaps", nil},
		{choice, "automatic", "auto"}, {choice, "en", "en"}, {choice, "fr", nil},
		{number, "12.5", 12.5}, {number, "4", nil}, {number, "x", nil}, {number, "NaN", nil},
		{feature.Setting{Kind: feature.Number}, "-1", -1.0}, {feature.Setting{Kind: feature.Number}, "Inf", nil},
		{feature.Setting{Kind: feature.Text}, " a b ", "a b"},
	} {
		got, err := Read(c.s, c.text)
		if got != c.want || (err == nil) != (c.want != nil) {
			t.Errorf("%s %q is %v, %v", c.s.Kind, c.text, got, err)
		}
	}
	if Label(feature.Setting{Kind: feature.Secret, Value: true}) != "stored" {
		t.Error("a secret is told")
	}
}

// wanting is a component one of whose values has to be downloaded.
type wanting struct{ *featuretest.Browser }

func (w wanting) Set(context.Context, string, any) error { return feature.ErrToFetch }

func TestASettingThatNeedsADownloadStartsIt(t *testing.T) {
	dir := t.TempDir()
	i := installs.New(filepath.Join(dir, "installs"), []string{filepath.Join(dir, "the installer")}, nil)
	w := wanting{&featuretest.Browser{Config: feature.Config{Dir: dir}, Dir: filepath.Join(dir, "browser")}}
	k := New([]feature.Feature{w}, feature.Config{Dir: dir}, i)
	if err := k.Set(t.Context(), "browser", "model", "large"); err == nil || !strings.Contains(err.Error(), "the installer") {
		t.Error(err)
	}
}
