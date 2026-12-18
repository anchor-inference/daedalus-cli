# Installing

```sh
curl -fsSL https://raw.githubusercontent.com/anchor-inference/daedalus-cli/main/scripts/install.sh | sh
```

```powershell
irm https://raw.githubusercontent.com/anchor-inference/daedalus-cli/main/scripts/install.ps1 | iex
```

Where only `wget` is at hand, `wget -qO- <the same address> | sh`.

Both take the newest release for amd64 or arm64 and install two programs that belong together:
`daedalus-cli`, with its short name `dae`, and `dae-engine`. On Linux they need no library of the system's
and run on any distribution; macOS has to be 12 or newer.

## Where it goes

| | folder | how `dae` is found everywhere |
|---|---|---|
| Linux, macOS | `~/.local/bin` | a line in the start files of bash, zsh, fish and sh, when the folder is not on the PATH yet |
| the same, as root | `/usr/local/bin` | it is on the PATH already |
| Windows | `%LOCALAPPDATA%\Programs\daedalus-cli` | the Path of your account, and of the open window |

The line ends in `# added by the dae installer`. A terminal that was open before does not know of it: open a new
one, or run the command the installer prints. On Windows the window it ran in knows at once. A program named `dae`
that is not this one is left alone, and the installer says so.

On Linux and macOS the script needs `curl` or `wget` and what every system has, on Windows PowerShell 5.1 or
newer. What root installed, root updates: `sudo dae update`.

## Options

| Linux, macOS | Windows | |
|---|---|---|
| `… \| sh -s -- --tag v0.26.0` | `$env:DAE_TAG = 'v0.26.0'` | a certain release |
| `… \| PREFIX=/opt/dae/bin sh` | | another folder |
| `--no-modify-path`, `DAE_NO_MODIFY_PATH=1` | `$env:DAE_NO_MODIFY_PATH = 1` | leave the PATH alone |
| `--from-source` | `-FromSource` | build it, from a clone |

On Windows the variables are set before the command. Building needs [Go](https://go.dev/dl),
[Rust](https://rustup.rs) and a C compiler, and the script says which of them is missing.

## How a release is checked

A release is signed with the project's key, which is written in the scripts, and they install nothing whose
signature or checksum does not hold. The script prints the key's fingerprint, which must be

```
f75fa5a293fdd55b36c794f4787f7af8646e4dac95e19d74e6288e55c357c285
```

## Updating

```sh
dae update               # the newest release, checked the same way
dae update --check       # only say whether there is one
dae update 0.26.0        # a certain one, older ones too
```

Conversations that are open go on with the version they were started with. Once a day, when you leave a
conversation, `dae` says if there is a newer release; `dae config set update_check false` turns the
question off. `-p` never asks.

## Uninstalling

```sh
curl -fsSL https://raw.githubusercontent.com/anchor-inference/daedalus-cli/main/scripts/install.sh | sh -s -- --uninstall
```

```powershell
$env:DAE_UNINSTALL = 1; irm https://raw.githubusercontent.com/anchor-inference/daedalus-cli/main/scripts/install.ps1 | iex
```

Run it as the user who installed it, with the same `PREFIX` if there was one.

This removes the programs and what was added to the PATH. `dae logout <provider>` before it takes your keys out
of the system's keychain. Settings and conversations stay in the folders named under
[Files and variables](usage.md#files-and-variables), which it prints; delete those too to keep nothing.
