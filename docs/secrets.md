# Secrets

Give the agent a password or a token to use without it, or the company that runs the model, ever seeing
the value.

```
/secrets                                                     in a conversation
dae secrets add -d "the router at 192.0.2.1" router_admin    asks for the value and does not show it
pass show router | dae secrets add router_admin
dae secrets add --here deploy_token                          for this project only
dae secrets list
dae secrets remove router_admin
```

A value is never an argument of a command, where the shell's history and every other program could read it.
It is kept where the keys of your providers are: the system's keychain, or a file only you can read.
`secrets.json` in the configuration folder holds the names and descriptions. Of two secrets with one name,
that of the project is used in the project, from every worktree of it.

## How it works

The agent is told the names and what they are for, and writes a variable in a command:

```bash
curl -u "admin:$DAE_SECRET_ROUTER_ADMIN" http://192.0.2.1/status
```

Only the process of a command that names the variable has the value; `env` in another one shows nothing.
When a command is put to you, the question says which secrets it gets. The same variables work in a command
you type after `!`.

Wherever a value comes back, `«secret:router_admin»` stands in its place: in what a command prints, in the
background too and while it still runs, in files the agent reads or searches, in what MCP servers and web
pages return, in what hooks say, in errors, in the conversation's file on disk, on the screen and on the
phone that looks on. It is also found

- in base64, alone or inside of something longer, as in the header `Authorization: Basic …`, and broken
  into lines;
- in a URL, in JSON and with the backslashes of a shell;
- in hexadecimal;
- cut in two by the pieces in which a program prints;
- line by line, for a key of several lines.

A value has at least 4 characters. One shorter than 8 is replaced only where it stands as a word of its
own, so that the password `admin` does not cut up `administrator`.

A secret that is deleted or replaced is still hidden until `dae` ends.

## What it does not protect from

- **A command that sends the value elsewhere.** A process has to have the value to use it, and can do with
  it what it likes. The agent is told not to, and you are asked about commands as your
  [permission mode](permissions.md) says; in `auto` most are not asked about. Give it a token that can do
  little, and take it back when the work is done.
- **A value that was changed on purpose**: reversed, encrypted, printed with a space between the letters.
  What is listed above is what programs do by themselves.
- **Pictures.** A screenshot with the password in it shows the password.
- **Files.** A command can write the value into a file, and there it stays. `dae` shows the agent the
  placeholder when it reads the file, other programs show the value. When the agent tries to write the
  placeholder into a file or a command it is refused, so a config file does not lose its password that way.
- **What was said before the secret was kept.** Conversations from then have the value in their files, and
  the model has read it.
- **Files of instructions.** `AGENTS.md`, `CLAUDE.md` and the descriptions of skills are read as you wrote
  them. Do not put a password there.
- **Other programs of yours.** Whoever can run commands as you can read the keychain, or the file.

MCP tools cannot be given a secret: their arguments would pass through the engine and its log. Put the
variable of a server into its own entry in the configuration.
