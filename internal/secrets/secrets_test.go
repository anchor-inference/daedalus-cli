package secrets

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/auth"
	"github.com/anchor-inference/daedalus-cli/internal/settings"
)

func keeper(t *testing.T, dir string) *Keeper {
	t.Helper()
	t.Setenv(auth.EnvStore, "file")
	store, err := auth.OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	return New(dir, store, nil)
}

func set(t *testing.T, k *Keeper, name, folder, value string) {
	t.Helper()
	if _, err := k.Set(Secret{Name: name, Folder: folder}, value); err != nil {
		t.Fatal(err)
	}
}

const value = `pa$$ wörd/"7\x+&` // what each of the spellings writes in another way

func TestAValueIsFoundInEverySpelling(t *testing.T) {
	k := keeper(t, t.TempDir())
	set(t, k, "router admin", "", value)
	inJSON, _ := json.Marshal(map[string]string{"p": value})
	for name, text := range map[string]string{
		"plain": "x" + value + "y", "query": "a?p=" + url.QueryEscape(value) + "&b", "path": "/" + url.PathEscape(value) + "/",
		"every byte of a url": "p=%70%61%24%24%20w%c3%b6rd%2f%227%5cx%2b%26", "json": string(inJSON),
		"json in ascii": `{"p": "pa$$ w\u00f6rd/\"7\\x+&"}`, "shell": `pa\$\$\ wörd/\"7\\x+\&`,
		"base64":       base64.StdEncoding.EncodeToString([]byte(value)),
		"basic":        "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("admin:"+value)),
		"in a token":   base64.RawURLEncoding.EncodeToString([]byte("me@" + value + "@you")),
		"twice":        k.Clean("x" + value),
		"already once": "«secret:router_admin»",
	} {
		got := k.Clean(text)
		if !strings.Contains(got, "«secret:router_admin»") || strings.Contains(got, value) || k.Clean(got) != got {
			t.Errorf("%s: %q became %q", name, text, got)
		}
	}
	for _, text := range []string{"", "nothing here", `100% \n \u00`, "%", `\`, strings.Repeat("QUJD", 50)} {
		if got := k.Clean(text); got != text {
			t.Errorf("%q became %q", text, got)
		}
	}
}

func TestAShortValueIsAWordOfItsOwn(t *testing.T) {
	k := keeper(t, t.TempDir())
	set(t, k, "admin", "", "admin")
	got := k.Clean("admin:admin administrator /home/admin, badmin admin")
	want := "«secret:admin»:«secret:admin» administrator /home/«secret:admin», badmin «secret:admin»"
	if got != want || k.Clean(got) != want {
		t.Errorf("%q", got)
	}
	if _, err := k.Set(Secret{Name: "pin"}, "123"); err == nil {
		t.Error("three characters were taken")
	}
}

func TestACertificateIsFoundLineByLineAndInWrappedBase64(t *testing.T) {
	k := keeper(t, t.TempDir())
	var lines []string
	for i := range 12 {
		lines = append(lines, strings.Repeat(string(rune('a'+i)), 5)+"Xy7/+"+strings.Repeat(string(rune('A'+i)), 40))
	}
	pem := "-----BEGIN PRIVATE KEY-----\n" + strings.Join(lines, "\n") + "\n-----END PRIVATE KEY-----"
	set(t, k, "key", "", pem+"\n")
	numbered := ""
	for i, line := range strings.Split(pem, "\n") {
		numbered += string(rune('0'+i%10)) + "\t" + line + "\r\n"
	}
	got := k.Clean(numbered)
	for _, line := range lines {
		if strings.Contains(got, line[:12]) {
			t.Fatalf("%s", got)
		}
	}
	if !strings.Contains(got, "BEGIN PRIVATE KEY") {
		t.Error("the frame says what it is and is not the secret")
	}
	for shift := range 3 {
		coded := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("-", shift) + pem + strings.Repeat("!", shift)))
		wrapped := ""
		for i, n := 0, 0; i < len(coded); i, n = i+76, n+1 {
			wrapped += "  " + string(rune('0'+n)) + "\t" + coded[i:min(i+76, len(coded))] + "\n"
		}
		got := k.Clean(wrapped)
		for _, f := range strings.Fields(strings.ReplaceAll(got, Placeholder("key"), " ")) {
			if len(f) > 6 {
				t.Errorf("shifted by %d, %q is left of\n%s", shift, f, got)
			}
		}
	}
}

func TestAStreamFindsWhatItsPiecesCut(t *testing.T) {
	k := keeper(t, t.TempDir())
	set(t, k, "token", "", "tok-0123456789")
	set(t, k, "pin", "", "4711")
	text := "a tok-0123456789 b tok-01234 c 4711 47112 " + base64.StdEncoding.EncodeToString([]byte("u:tok-0123456789")) + " to"
	want := k.Clean(text)
	if strings.Count(want, "«") != 3 {
		t.Fatalf("%q", want)
	}
	for size := 1; size <= len(text); size++ {
		var got strings.Builder
		s := k.Stream(func(p []byte) { got.Write(p) })
		for rest := text; rest != ""; {
			n := min(size, len(rest))
			if n, err := s.Write([]byte(rest[:n])); n == 0 || err != nil {
				t.Fatal(err)
			}
			if strings.Contains(got.String(), "tok-01234567") {
				t.Fatalf("in pieces of %d: %q", size, got.String())
			}
			rest = rest[n:]
		}
		s.Flush()
		if got.String() != want {
			t.Fatalf("in pieces of %d: %q", size, got.String())
		}
	}
	// What nothing can begin with is there at once.
	var got strings.Builder
	s := k.Stream(func(p []byte) { got.Write(p) })
	_, _ = s.Write([]byte("Password? "))
	if got.String() != "Password? " {
		t.Errorf("%q", got.String())
	}
}

func TestWhatCountsWhereAndWhatACommandGets(t *testing.T) {
	root := t.TempDir()
	repo, other := filepath.Join(root, "repo"), filepath.Join(root, "other")
	for _, dir := range []string{repo, other} {
		_ = os.MkdirAll(dir, 0o755)
	}
	if err := exec.Command("git", "-C", repo, "init", "-q").Run(); err != nil {
		t.Skip("there is no git")
	}
	k := keeper(t, filepath.Join(root, "config"))
	set(t, k, "db", "", "everywhere-1")
	project := settings.Repository(repo)
	set(t, k, "db", project, "here-only-1")
	set(t, k, "deploy", project, "deploy-key-1")

	env, err := k.Environment(filepath.Join(repo), `psql "$DAE_SECRET_DB" && echo $OTHER`)
	if err != nil || len(env) != 1 || env["DAE_SECRET_DB"] != "here-only-1" {
		t.Errorf("%v %v", env, err)
	}
	if env, err := k.Environment(other, `echo ${DAE_SECRET_DB}`); err != nil || env["DAE_SECRET_DB"] != "everywhere-1" {
		t.Errorf("%v %v", env, err)
	}
	if _, err := k.Environment(other, `echo $DAE_SECRET_DEPLOY`); err == nil || !strings.Contains(err.Error(), "$DAE_SECRET_DB") {
		t.Errorf("%v", err)
	}
	if env, err := k.Environment(repo, "env"); env != nil || err != nil {
		t.Errorf("%v %v", env, err)
	}
	// It is hidden in every folder.
	if got := k.Clean("deploy-key-1"); got != "«secret:deploy»" {
		t.Errorf("%q", got)
	}
	// One that is gone or was replaced is still hidden.
	set(t, k, "db", "", "everywhere-2")
	if err := k.Remove(Secret{Name: "deploy", Folder: project}); err != nil {
		t.Fatal(err)
	}
	if got := k.Clean("deploy-key-1 everywhere-1 everywhere-2"); got != "«secret:deploy» «secret:db» «secret:db»" {
		t.Errorf("%q", got)
	}
	raw, _ := os.ReadFile(filepath.Join(root, "config", "secrets.json"))
	if strings.Contains(string(raw), "everywhere-") || !strings.Contains(string(raw), `"db"`) {
		t.Errorf("%s", raw)
	}
}

func For(t *testing.T, k *Keeper, cwd string) []Secret {
	t.Helper()
	list, err := k.For(cwd)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func TestTwoProgramsAddAtOnceAndSeeEachOther(t *testing.T) {
	dir := t.TempDir()
	one, two := keeper(t, dir), keeper(t, dir)
	var wg sync.WaitGroup
	for i := range 8 {
		for _, k := range []*Keeper{one, two} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				name := map[*Keeper]string{one: "a", two: "b"}[k] + string(rune('a'+i))
				if _, err := k.Set(Secret{Name: name}, "value-of-"+name); err != nil {
					t.Error(err)
				}
			}()
		}
	}
	wg.Wait()
	if got := For(t, one, dir); len(got) != 16 {
		t.Fatalf("%d of 16 are there", len(got))
	}
	set(t, two, "late", "", "a-late-value")
	time.Sleep(lookAgain + 50*time.Millisecond)
	if got := one.Clean("a-late-value"); got != "«secret:late»" {
		t.Errorf("%q", got)
	}
}

func TestEverythingInAValueIsCleaned(t *testing.T) {
	k := keeper(t, t.TempDir())
	set(t, k, "token", "", "tok-0123456789")
	type inner struct {
		Text    string
		DataB64 string
		hidden  string
	}
	type outer struct {
		At    time.Time
		One   *inner
		Many  []inner
		Any   any
		None  *inner
		Named map[string]any
	}
	at := time.Now()
	one := inner{"a tok-0123456789", "tok-0123456789", "tok-0123456789"}
	in := outer{At: at, One: &one, Many: []inner{one}, Any: map[string]any{"a": []any{"tok-0123456789", 3}}}
	got := Everywhere[any](k, in).(outer)
	raw, _ := json.Marshal(got)
	if strings.Count(string(raw), "«secret:token»") != 3 || got.One.hidden != one.hidden || !got.At.Equal(at) || got.None != nil {
		t.Errorf("%s", raw)
	}
	if one.Text != "a tok-0123456789" {
		t.Error("the value itself was changed")
	}
	if raw, _ := json.Marshal(Everywhere[any](k, map[string]any{"tok-0123456789": 1})); string(raw) != `{"«secret:token»":1}` {
		t.Errorf("a key: %s", raw)
	}
	set(t, k, "pin", "", "12345678")
	decoder := json.NewDecoder(strings.NewReader(`[12345678, 87654321]`))
	decoder.UseNumber()
	var numbers any
	_ = decoder.Decode(&numbers)
	if raw, err := json.Marshal(Everywhere(k, numbers)); string(raw) != `["«secret:pin»",87654321]` {
		t.Errorf("%s %v", raw, err)
	}
	if Everywhere[any](k, nil) != nil || Everywhere[any](nil, "x") != "x" {
		t.Error("nothing is not left alone")
	}
}

func TestPlaceholdersAndKeysAreKnown(t *testing.T) {
	k := keeper(t, t.TempDir())
	set(t, k, "token", "", "tok-0123456789")
	if got := k.Shown("a «secret:other» «secret:token»"); got != "token" {
		t.Errorf("%q", got)
	}
	if got := k.Shown("«secret:other»"); got != "" {
		t.Errorf("%q", got)
	}
	if _, err := k.Used(t.TempDir(), "grep DAE_SECRET_NAME docs"); err != nil {
		t.Error(err)
	}
	if _, err := k.Used(t.TempDir(), "curl $env:DAE_SECRET_NAME"); err == nil {
		t.Error("an unknown secret was let through")
	}
	if !LooksLikeKey("it is ghp_"+strings.Repeat("a1", 18)) || LooksLikeKey("ask-me-anything about sk-learn") {
		t.Error("keys are not told from words")
	}
}
