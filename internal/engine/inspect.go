package engine

import (
	"context"
	"path/filepath"
)

// Alone is how an engine is started that answers without a conversation, and without any key.
func Alone(configDir, dataDir, version string) Options {
	return Options{Initialize: Initialize{
		Client: ClientInfo{Name: "dae", Version: version}, ConfigDir: configDir, DataDir: dataDir,
		LogFile: filepath.Join(dataDir, "engine.log"), Credentials: map[string]string{},
	}}
}

// Once starts an engine for one question.
func Once(ctx context.Context, opt Options, method string, params, result any) error {
	p, err := Start(ctx, opt)
	if err != nil {
		return err
	}
	defer p.Close()
	return p.Call(ctx, method, params, result)
}

// Brought is what a skill or a package would bring, as the engine will take it once it is installed.
type Brought struct {
	// Files are the skills, the commands and the agents, in the order they were given.
	Files []BroughtFile `json:"files"`
	// Hooks and Servers are lines: what runs, or where something is sent.
	Hooks   []string `json:"hooks"`
	Servers []string `json:"servers"`
	// Problems are sentences about what cannot be read and is not used.
	Problems []string `json:"problems"`
}

// BroughtFile is what the front matter of one Markdown file says.
type BroughtFile struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Tools are those that need no permission while it is in use.
	Tools []string `json:"tools"`
	Hooks []string `json:"hooks"`
}

// Inspect asks what would be brought by a package that is written as in the registry of the packages.
func Inspect(ctx context.Context, opt Options, pack any) (Brought, error) {
	var b Brought
	err := Once(ctx, opt, "extensions.inspect", map[string]any{"package": pack}, &b)
	return b, err
}
