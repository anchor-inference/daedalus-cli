package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/app"
	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/settings"
)

const configUsage = `Settings are JSON files; a later one is laid over the one before.

  %[1]s config [list]                    the files there are and what they set
  %[1]s config get <key>                 the value in force of the person's and the project's files
  %[1]s config set <key> <value>         a JSON value, or a text
  %[1]s config unset <key>
  %[1]s config path                      the file that set and unset change

  -s, --scope user|project|local      the file to change (default: user)

A key may go deeper with dots: providers.work.base_url. Keys worth knowing: model, small_model,
effort, permissions.default_mode, env, hooks, mcp_servers, providers, read_claude_settings, start, update_check.
`

func cmdConfig(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("config", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	scope := permission.ScopeUser
	help := false
	fs.StringVar(&scope, "s", scope, "")
	fs.StringVar(&scope, "scope", scope, "")
	fs.BoolVar(&help, "h", false, "")
	fs.BoolVar(&help, "help", false, "")
	if err := fs.Parse(permute(fs, args)); err != nil {
		return fail(stderr, usageError{fmt.Errorf("config: %w", err)})
	}
	verb := fs.Arg(0)
	if help || verb == "help" {
		fmt.Fprintf(stdout, configUsage, name())
		return 0
	}
	o, err := localOptions()
	if err != nil {
		return fail(stderr, err)
	}
	p := settings.Places{Cwd: o.Cwd, ConfigDir: o.ConfigDir, Trusted: true}
	path, err := p.File(scope)
	if err != nil {
		return fail(stderr, usageError{err})
	}
	keys := strings.Split(fs.Arg(1), ".")
	need := func(n int) error {
		if fs.NArg() != n+1 || n > 0 && fs.Arg(1) == "" {
			return usageError{fmt.Errorf("config %s takes %d argument(s); `%s config --help` says more", verb, n, name())}
		}
		return nil
	}
	switch verb {
	case "", "list":
		err = configList(p, stdout)
	case "path":
		if err = need(0); err == nil {
			fmt.Fprintln(stdout, path)
		}
	case "get":
		if err = need(1); err == nil {
			err = configGet(p, keys, stdout)
		}
	case "set":
		if err = need(2); err == nil {
			var value any = fs.Arg(2)
			var parsed json.RawMessage
			if json.Unmarshal([]byte(fs.Arg(2)), &parsed) == nil {
				value = parsed
			}
			if fs.Arg(1) == "permissions.default_mode" {
				if _, bad := permission.ParseMode(fs.Arg(2), false); bad != nil {
					return fail(stderr, usageError{bad})
				}
			}
			err = p.Edit(scope, func(o *config.Object) error { return put(o, keys, value) })
		}
	case "unset":
		if err = need(1); err == nil {
			err = p.Edit(scope, func(o *config.Object) error { return put(o, keys, nil) })
		}
	default:
		fmt.Fprintf(stderr, "%s config: there is no %q; list, get, set, unset and path there are\n", name(), verb)
		return app.ExitUsage
	}
	if err != nil {
		return fail(stderr, err)
	}
	return 0
}

// put sets a value at a path of keys, or takes it away when it is nil.
func put(o *config.Object, keys []string, value any) error {
	if len(keys) == 1 {
		if value == nil {
			o.Delete(keys[0])
			return nil
		}
		return o.Set(keys[0], value)
	}
	inner, err := o.Object(keys[0])
	if err != nil {
		return err
	}
	if err := put(inner, keys[1:], value); err != nil {
		return err
	}
	if value == nil && len(inner.Keys()) == 0 {
		o.Delete(keys[0])
		return nil
	}
	return o.Set(keys[0], inner)
}

// configFiles are ours, the weakest first.
func configFiles(p settings.Places) (scopes, paths []string) {
	for _, scope := range []string{permission.ScopeUser, permission.ScopeProject, permission.ScopeLocal} {
		path, err := p.File(scope)
		if err != nil {
			continue
		}
		if _, err := os.Stat(path); err == nil {
			scopes, paths = append(scopes, scope), append(paths, path)
		}
	}
	return scopes, paths
}

func configGet(p settings.Places, keys []string, stdout io.Writer) error {
	_, paths := configFiles(p)
	for i := len(paths) - 1; i >= 0; i-- {
		o, err := config.ReadObject(paths[i])
		if err != nil {
			return err
		}
		for _, k := range keys[:len(keys)-1] {
			if o, err = o.Object(k); err != nil {
				return err
			}
		}
		var value any
		if !o.Get(keys[len(keys)-1], &value) {
			continue
		}
		if text, ok := value.(string); ok {
			fmt.Fprintln(stdout, text)
			return nil
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		return enc.Encode(value)
	}
	return errors.New("it is not set")
}

// configList shows plain values and only the size of the rest: `env` and `mcp_servers` are where
// people keep tokens.
func configList(p settings.Places, stdout io.Writer) error {
	scopes, paths := configFiles(p)
	if len(paths) == 0 {
		path, _ := p.File(permission.ScopeUser)
		fmt.Fprintf(stdout, "Nothing is set yet. Yours would be in %s\n", path)
		return nil
	}
	for i, path := range paths {
		o, err := config.ReadObject(path)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s  (%s)\n", path, scopes[i])
		for _, k := range o.Keys() {
			var value any
			o.Get(k, &value)
			switch v := value.(type) {
			case map[string]any:
				fmt.Fprintf(stdout, "  %s: %d entries\n", k, len(v))
			case []any:
				fmt.Fprintf(stdout, "  %s: %d entries\n", k, len(v))
			default:
				fmt.Fprintf(stdout, "  %s: %v\n", k, v)
			}
		}
	}
	return nil
}
