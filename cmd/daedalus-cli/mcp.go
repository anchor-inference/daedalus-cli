package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/anchor-inference/daedalus-cli/internal/app"
	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/settings"
)

const mcpUsage = `MCP servers give the agent more tools.

  %[1]s mcp add [flags] <name> <command> [args...]        a program on this machine
  %[1]s mcp add [flags] <name> -- <command> [args...]     the same, with flags of its own
  %[1]s mcp add [flags] <name> <url>                      a server over HTTP
  %[1]s mcp add-json [--scope SCOPE] <name> '<json>'      an entry in the form of .mcp.json
  %[1]s mcp list
  %[1]s mcp get <name>
  %[1]s mcp remove [--scope SCOPE] <name>

  -s, --scope SCOPE       local (default: this project, for you alone), project (shared through the
                          repository), user (all your projects)
  -t, --transport KIND    stdio or http; told from the address when left out
  -e, --env NAME=VALUE    a variable for the program (may be repeated)
  -H, --header "N: V"     a header of every request (may be repeated)

Servers of .mcp.json and of Claude Code's configuration are used as well; they are not changed here.
`

// serverEntry is one configured server and where it was found.
type serverEntry struct {
	name, scope, file string
	ours              bool
	raw               json.RawMessage
}

func cmdMCP(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintf(stdout, mcpUsage, name())
		return 0
	}
	o, err := localOptions()
	if err != nil {
		return fail(stderr, err)
	}
	places := settings.Places{Cwd: o.Cwd, ConfigDir: o.ConfigDir, Trusted: true}
	switch args[0] {
	case "add":
		err = mcpAdd(places, args[1:], stdout)
	case "add-json":
		err = mcpAddJSON(places, args[1:], stdout)
	case "list":
		err = mcpList(places, o.Trusted, stdout)
	case "get":
		err = mcpGet(places, args[1:], stdout)
	case "remove", "rm":
		err = mcpRemove(places, args[1:], stdout)
	default:
		fmt.Fprintf(stderr, "%s mcp: there is no %q; add, add-json, list, get and remove there are\n", name(), args[0])
		return app.ExitUsage
	}
	if err != nil {
		return fail(stderr, err)
	}
	return 0
}

// serverName is what may stand in a tool's name, mcp__<server>__<tool>.
var serverName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func mcpAdd(p settings.Places, args []string, stdout io.Writer) error {
	// Flags stand before the name; what follows it belongs to the program. Claude Code also takes
	// them between the name and `--`, so those are moved.
	if at := slices.Index(args, "--"); at > 0 {
		fs, _ := mcpFlags()
		args = append(permute(fs, args[:at]), args[at+1:]...)
	}
	fs, f := mcpFlags()
	if err := fs.Parse(args); err != nil {
		return usageError{fmt.Errorf("mcp add: %w", err)}
	}
	rest := fs.Args()
	if len(rest) > 1 && rest[1] == "--" {
		rest = append(rest[:1:1], rest[2:]...)
	}
	if len(rest) < 2 {
		return usageError{errors.New("mcp add: a name and a command or an address are needed, as in `dae mcp add docs https://example.com/mcp`")}
	}
	entry := map[string]any{}
	target := rest[1]
	address := strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://")
	if address && len(rest) > 2 {
		// An address takes no arguments, so what follows it are flags of ours.
		if err := fs.Parse(permute(fs, rest[2:])); err != nil {
			return usageError{fmt.Errorf("mcp add: %w", err)}
		}
		rest = append(rest[:2:2], fs.Args()...)
	}
	kind := f.transport
	if kind == "" {
		kind = "stdio"
		if address {
			kind = "http"
		}
	}
	switch kind {
	case "http", "streamable-http":
		if !address || len(rest) > 2 {
			return usageError{errors.New("mcp add: an HTTP server takes one address that begins with http:// or https://")}
		}
		entry["type"], entry["url"] = "http", target
		if len(f.env) > 0 {
			return usageError{errors.New("mcp add: --env is for a program; an HTTP server takes --header")}
		}
		headers := map[string]string{}
		for _, h := range f.headers {
			k, v, ok := strings.Cut(h, ":")
			if !ok || strings.TrimSpace(k) == "" {
				return usageError{fmt.Errorf("mcp add: --header %q is not \"Name: value\"", k)}
			}
			headers[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
		if len(headers) > 0 {
			entry["headers"] = headers
		}
	case "stdio":
		if len(f.headers) > 0 {
			return usageError{errors.New("mcp add: --header is for an HTTP server; a program takes --env")}
		}
		entry["command"] = target
		if len(rest) > 2 {
			entry["args"] = rest[2:]
		}
		env := map[string]string{}
		for _, e := range f.env {
			k, v, ok := strings.Cut(e, "=")
			if !ok || k == "" {
				return usageError{fmt.Errorf("mcp add: --env %q is not NAME=value", k)}
			}
			env[k] = v
		}
		if len(env) > 0 {
			entry["env"] = env
		}
	default:
		return usageError{fmt.Errorf("mcp add: transport %q: stdio and http are supported", kind)}
	}
	return mcpPut(p, f.scope, rest[0], entry, stdout)
}

type mcpFlagValues struct {
	scope, transport string
	env, headers     list
}

func mcpFlags() (*flag.FlagSet, *mcpFlagValues) {
	f := &mcpFlagValues{}
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	for _, n := range []string{"s", "scope"} {
		fs.StringVar(&f.scope, n, "", "")
	}
	for _, n := range []string{"t", "transport"} {
		fs.StringVar(&f.transport, n, "", "")
	}
	for _, n := range []string{"e", "env"} {
		fs.Var(&f.env, n, "")
	}
	for _, n := range []string{"H", "header"} {
		fs.Var(&f.headers, n, "")
	}
	return fs, f
}

func mcpAddJSON(p settings.Places, args []string, stdout io.Writer) error {
	fs, f := mcpFlags()
	if err := fs.Parse(permute(fs, args)); err != nil {
		return usageError{fmt.Errorf("mcp add-json: %w", err)}
	}
	if fs.NArg() != 2 {
		return usageError{errors.New("mcp add-json: a name and one JSON object are needed")}
	}
	entry := map[string]any{}
	if err := json.Unmarshal([]byte(fs.Arg(1)), &entry); err != nil {
		return usageError{fmt.Errorf("mcp add-json: %w", err)}
	}
	if entry["command"] == nil && entry["url"] == nil {
		return usageError{errors.New("mcp add-json: the entry has neither a `command` nor a `url`")}
	}
	return mcpPut(p, f.scope, fs.Arg(0), entry, stdout)
}

func mcpPut(p settings.Places, scope, server string, entry map[string]any, stdout io.Writer) error {
	if !serverName.MatchString(server) {
		return usageError{fmt.Errorf("%q cannot be a server's name: letters, digits, - and _ can", server)}
	}
	if scope == "" {
		scope = permission.ScopeLocal
	}
	path, err := p.File(scope)
	if err != nil {
		return usageError{err}
	}
	err = p.Edit(scope, func(o *config.Object) error {
		servers, err := o.Object("mcp_servers")
		if err != nil {
			return err
		}
		if err := servers.Set(server, entry); err != nil {
			return err
		}
		return o.Set("mcp_servers", servers)
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Added %s to %s. It is there from the next conversation on.\n", server, path)
	return nil
}

// mcpServers are all servers in the order the engine lays them, the weakest first.
func mcpServers(p settings.Places) ([]serverEntry, error) {
	var found []serverEntry
	read := func(path, key, scope string, ours bool) error {
		o, err := config.ReadObject(path)
		if err != nil {
			return err
		}
		servers, err := o.Object(key)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		for _, n := range servers.Keys() {
			var raw json.RawMessage
			servers.Get(n, &raw)
			found = append(found, serverEntry{name: n, scope: scope, file: path, ours: ours, raw: raw})
		}
		return nil
	}
	// Claude Code's own file is no place to complain about: one that cannot be read has no servers.
	theirs := func(scope string, inside ...string) {
		if !p.ReadsClaude() {
			return
		}
		o, err := config.ReadObject(p.ClaudeFile())
		for _, key := range append(inside, "mcpServers") {
			if err != nil {
				return
			}
			o, err = o.Object(key)
		}
		if err != nil {
			return
		}
		for _, n := range o.Keys() {
			var raw json.RawMessage
			o.Get(n, &raw)
			found = append(found, serverEntry{name: n, scope: scope, file: p.ClaudeFile(), raw: raw})
		}
	}
	theirs(permission.ScopeUser)
	user, _ := p.File(permission.ScopeUser)
	if err := read(user, "mcp_servers", permission.ScopeUser, true); err != nil {
		return nil, err
	}
	shared := filepath.Join(p.Project(), ".mcp.json")
	if _, err := os.Stat(shared); err == nil {
		if err := read(shared, "mcpServers", permission.ScopeProject, false); err != nil {
			return nil, err
		}
	}
	theirs(permission.ScopeLocal, "projects", p.Project())
	if p.Cwd != p.Project() {
		theirs(permission.ScopeLocal, "projects", p.Cwd)
	}
	for _, scope := range []string{permission.ScopeProject, permission.ScopeLocal} {
		path, _ := p.File(scope)
		if err := read(path, "mcp_servers", scope, true); err != nil {
			return nil, err
		}
	}
	return found, nil
}

func (s serverEntry) summary() string {
	var e struct {
		URL     string   `json:"url"`
		Command string   `json:"command"`
		Args    []string `json:"args"`
	}
	_ = json.Unmarshal(s.raw, &e)
	if e.URL != "" {
		return e.URL
	}
	return strings.Join(append([]string{e.Command}, e.Args...), " ")
}

func mcpList(p settings.Places, trusted bool, stdout io.Writer) error {
	found, err := mcpServers(p)
	if err != nil {
		return err
	}
	if len(found) == 0 {
		fmt.Fprintf(stdout, "No MCP server is set up. `%s mcp add` adds one.\n", name())
		return nil
	}
	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tSCOPE\tSERVER")
	for i, s := range found {
		note := ""
		if slices.ContainsFunc(found[i+1:], func(o serverEntry) bool { return o.name == s.name }) {
			note = "  (replaced by the one below)"
		} else if s.scope != permission.ScopeUser && !trusted {
			note = "  (not used until you trust this folder)"
		}
		fmt.Fprintf(w, "%s\t%s\t%s%s\n", s.name, s.scope, s.summary(), note)
	}
	w.Flush()
	fmt.Fprintln(stdout, "\n/mcp in a conversation shows whether they are connected.")
	return nil
}

func mcpGet(p settings.Places, args []string, stdout io.Writer) error {
	if len(args) != 1 {
		return usageError{errors.New("mcp get: name one server")}
	}
	found, err := mcpServers(p)
	if err != nil {
		return err
	}
	for i := len(found) - 1; i >= 0; i-- {
		s := found[i]
		if s.name != args[0] {
			continue
		}
		fmt.Fprintf(stdout, "%s\n  scope   %s\n  file    %s\n  server  %s\n", s.name, s.scope, s.file, s.summary())
		var e struct {
			Env     map[string]string `json:"env"`
			Headers map[string]string `json:"headers"`
		}
		_ = json.Unmarshal(s.raw, &e)
		// The values are where tokens are kept, and this is printed into terminals that are recorded.
		for label, values := range map[string]map[string]string{"env": e.Env, "headers": e.Headers} {
			var names []string
			for n := range values {
				names = append(names, n)
			}
			if slices.Sort(names); len(names) > 0 {
				fmt.Fprintf(stdout, "  %-7s %s (values not shown)\n", label, strings.Join(names, ", "))
			}
		}
		return nil
	}
	return fmt.Errorf("there is no MCP server %q", args[0])
}

func mcpRemove(p settings.Places, args []string, stdout io.Writer) error {
	fs, f := mcpFlags()
	if err := fs.Parse(permute(fs, args)); err != nil {
		return usageError{fmt.Errorf("mcp remove: %w", err)}
	}
	if fs.NArg() != 1 {
		return usageError{errors.New("mcp remove: name one server")}
	}
	found, err := mcpServers(p)
	if err != nil {
		return err
	}
	var mine, others []serverEntry
	for _, s := range found {
		switch {
		case s.name != fs.Arg(0) || f.scope != "" && s.scope != f.scope:
		case s.ours:
			mine = append(mine, s)
		default:
			others = append(others, s)
		}
	}
	switch {
	case len(mine) == 0 && len(others) > 0:
		return fmt.Errorf("%s is set up in %s, which is not only ours: take it out there, or turn it off with /mcp", fs.Arg(0), others[0].file)
	case len(mine) == 0:
		return fmt.Errorf("there is no MCP server %q", fs.Arg(0))
	case len(mine) > 1:
		return usageError{fmt.Errorf("%s is set up in two scopes: say which with --scope", fs.Arg(0))}
	}
	s := mine[0]
	err = p.Edit(s.scope, func(o *config.Object) error {
		servers, err := o.Object("mcp_servers")
		if err != nil {
			return err
		}
		servers.Delete(s.name)
		if len(servers.Keys()) == 0 {
			o.Delete("mcp_servers")
			return nil
		}
		return o.Set("mcp_servers", servers)
	})
	if err == nil {
		fmt.Fprintf(stdout, "Removed %s from %s.\n", s.name, s.file)
	}
	return err
}
