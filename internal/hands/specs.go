package hands

import (
	"fmt"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
)

// text, number, yesNo and list are the few shapes the arguments have.
func text(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}
func number(description string) map[string]any {
	return map[string]any{"type": "integer", "description": description}
}
func yesNo(description string) map[string]any {
	return map[string]any{"type": "boolean", "description": description}
}
func object(properties map[string]any, required ...string) map[string]any {
	o := map[string]any{"type": "object", "properties": properties}
	if len(required) > 0 {
		o["required"] = required
	}
	return o
}

// Specs are the tools as the engine offers them to a model. They are sent with every request, so a
// word here is paid for many times; what a tool does not say it says when it is used wrongly.
//
// None has a time limit for the engine to keep: its clock would run while a question waits for the
// person. Commands keep their own time, and everything stops when the turn is interrupted.
func (h *Hands) Specs() []engine.ToolSpec {
	sh := "bash"
	if !h.shell.posix {
		sh = "PowerShell"
	} else if !h.shell.bash {
		sh = "sh"
	}
	edit := map[string]any{
		"file_path": text("The file"), "old_string": text("The exact text to replace, unique in the file"), "new_string": text("What takes its place"),
		"replace_all": yesNo("Replace every occurrence"),
	}
	more := map[string]any{"type": "array", "description": "Several edits in one call, made in order, all or none; file_path may differ between them", "items": object(edit, "old_string", "new_string")}
	withMore := map[string]any{"edits": more}
	for k, v := range edit {
		withMore[k] = v
	}
	return []engine.ToolSpec{
		{
			Name: "Bash",
			Description: fmt.Sprintf("Run a command in %s. Every call starts in the working folder, in a fresh shell. Chain what belongs together with && in one call, and make independent calls in parallel. "+
				"A command that takes longer than its timeout goes on in the background and you are told when it ends: do not poll or sleep. Long output is cut in the middle and kept in a file. "+
				"Nobody can answer a prompt. $TMPDIR is for scratch files. Use Read, Grep, Glob and the edit tool rather than cat, grep, find and sed.", sh),
			InputSchema: object(map[string]any{
				"command":           text("The command"),
				"description":       text("What it does, in 5 to 10 words, for the person"),
				"timeout":           number("Milliseconds to wait before it goes to the background (default 120000, at most 600000)"),
				"run_in_background": yesNo("Do not wait at all: for servers and watchers"),
			}, "command"),
			Parallel: true,
		},
		{
			Name:        "BashOutput",
			Description: "Read what a background command has printed since the last look, and its state.",
			InputSchema: object(map[string]any{
				"bash_id": text("Its id"), "wait": number("Seconds to wait for its end (at most 600)"), "filter": text("Only lines matching this regular expression"),
			}, "bash_id"),
			ReadOnly: true, Parallel: true,
		},
		{
			Name: "KillShell", Description: "End a background command.",
			InputSchema: object(map[string]any{"shell_id": text("Its id")}, "shell_id"),
		},
		{
			Name: "Read",
			Description: "Read a file, with line numbers. Pictures are shown, notebooks and PDFs turned into text. " +
				"Read the whole file unless it is very large, and several files in parallel.",
			InputSchema: object(map[string]any{
				"file_path": text("The file, absolute or from the working folder"), "offset": number("First line"), "limit": number("How many lines (default 2000)"),
				"pages": text("Pages of a PDF, e.g. 1-5"),
			}, "file_path"),
			ReadOnly: true, Parallel: true,
		},
		{
			Name: "Write", Description: "Create a file or replace it whole. An existing file must have been read before. To change a part, edit it instead.",
			InputSchema: object(map[string]any{"file_path": text("The file"), "content": text("Its whole text")}, "file_path", "content"),
		},
		{
			Name: "Edit",
			Description: "Replace exact text in files. old_string must match the file to the space, without Read's line numbers, and be there once; keep it as short as that allows. " +
				"The file need not be read first when you know the text. Make all changes you know of in one call, with edits.",
			InputSchema: object(withMore), Families: []string{"anthropic", "other"},
		},
		{
			Name: "ApplyPatch",
			Description: "Change, create, move and delete files with one patch:\n*** Begin Patch\n*** Update File: src/a.py\n*** Move to: src/b.py\n@@ def f():\n unchanged line\n-old line\n+new line\n" +
				"*** Add File: src/c.py\n+text\n*** Delete File: src/d.py\n*** End Patch\n" +
				"Give three unchanged lines around a change, and @@ with the enclosing function or class where they are not unique. All files are changed, or none.",
			InputSchema: object(map[string]any{"input": text("The patch")}, "input"), Families: []string{"openai"},
		},
		{
			Name:        "Grep",
			Description: "Search file contents with a regular expression (RE2). Files in .gitignore are left out.",
			InputSchema: object(map[string]any{
				"pattern": text("The expression"), "path": text("File or folder (default: the working folder)"), "glob": text("Only these files, e.g. *.{ts,tsx}"),
				"output_mode": map[string]any{"type": "string", "enum": []string{"files_with_matches", "content", "count"}, "description": "Default files_with_matches, the newest first"},
				"-i":          yesNo("Ignore case"), "-A": number("Lines after a match"), "-B": number("Lines before"), "-C": number("Lines around"),
				"multiline": yesNo("Let . match line ends"), "head_limit": number("At most this many lines or files (default 250)"),
			}, "pattern"),
			ReadOnly: true, Parallel: true,
		},
		{
			Name: "Glob", Description: "Find files by name, e.g. src/**/*.ts; the newest first. Files in .gitignore are left out.",
			InputSchema: object(map[string]any{"pattern": text("The pattern"), "path": text("Folder to look in")}, "pattern"),
			ReadOnly:    true, Parallel: true,
		},
		{
			Name: "Verify",
			Description: "Check a claim with a command, and keep a receipt: exit code, tests run, time, digest of the output.\n" +
				"Use it for what you are going to say is so: the tests pass, the service answers, the file is valid. The person sees the claim with what came of it, so choose a command from which the claim can be read. " +
				"Exit code 0 is verified, unless a test runner ran no test. A failure anywhere in a pipe is a failure, and so is a program that `head` cuts short.",
			InputSchema: object(map[string]any{
				"claim": text("What is so when the command succeeds, in one sentence"), "command": text("The command, as Bash takes it"),
				"timeout_seconds": number("The check is stopped after this long and counts as failed (default 600, at most 3600)"),
			}, "claim", "command"),
			Deferred: true,
		},
		{
			Name: "WaitFor",
			Description: "Wait for one thing: a background command, a line in a log, the end of a process, a file, or an open port.\n" +
				"Use it instead of a loop with sleep. Name one: bash_id (its end, or with pattern a line it prints), log with pattern, pid, path (until it is there), or port. " +
				"It answers when it happened, or when the time is up. A wait of more than 600 seconds, or with background, goes on in the background and you are told when it ends; BashOutput and KillShell take its id. " +
				"You are told of the end of a background command without this: wait for it only if you can do nothing else before.",
			InputSchema: object(map[string]any{
				"bash_id": text("The id of a background command"), "log": text("A log file, searched from its beginning"), "pattern": text("A regular expression for the line"),
				"pid": number("A process"), "path": text("A file or folder"), "port": number("A TCP port"), "host": text("Where the port is (default: this machine)"),
				"timeout_seconds": number("Give up after this long (default 600, at most 86400)"), "background": yesNo("Do not wait here"),
			}),
			ReadOnly: true, Parallel: true, Deferred: true,
		},
	}
}
