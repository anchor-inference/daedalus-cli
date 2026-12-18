package hands

import (
	"os"
	"regexp"
	"slices"
	"strings"
)

// secretNames are the variables whose values are keys by their name.
var secretNames = regexp.MustCompile(`(?i)(api_?key|access_?key|private_?key|secret|token|password|passwd)`)

// minSecret keeps a password such as "postgres" from being cut out of every line that says it.
const minSecret = 16

// secretsOf finds the keys in the environment the commands get. What they print goes to the provider
// of the model and into the conversation's file, and `env`, or a script that echoes its settings, is no
// reason for a key to go there. The commands themselves still get the keys: tests and tools need them.
// It is no wall, since a program can print a key in another form.
func secretsOf(environ []string, more map[string]string) *strings.Replacer {
	for k, v := range more {
		environ = append(slices.Clip(environ), k+"="+v)
	}
	var found [][2]string
	for _, e := range environ {
		name, value, _ := strings.Cut(e, "=")
		// A path or a sentence is where a key is, or what it is for.
		if len(value) < minSecret || !secretNames.MatchString(name) || strings.ContainsAny(value, " \t\n") || strings.HasPrefix(value, "/") {
			continue
		}
		found = append(found, [2]string{value, "[the value of " + name + " is not shown]"})
	}
	// The longest first: one key may begin with another.
	slices.SortFunc(found, func(a, b [2]string) int { return len(b[0]) - len(a[0]) })
	var pairs []string
	for _, f := range found {
		pairs = append(pairs, f[0], f[1])
	}
	return strings.NewReplacer(pairs...)
}

// plain is what a command printed, for the agent: as a person sees it, and without keys.
func (h *Hands) plain(b []byte) string { return h.secrets.Replace(plain(b)) }

// Plain is the same for the output of something that is not one of the hands' commands. env are the
// variables it got beside those of this process.
func Plain(b []byte, env map[string]string) string {
	return secretsOf(os.Environ(), env).Replace(plain(b))
}
