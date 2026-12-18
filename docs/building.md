# Building and releasing

The engine is Rust, in `engine/`; the client is Go and looks for it beside itself, or where `DAE_ENGINE`
says.

```sh
(cd engine && cargo build -p dae-engine)
go build -o dae ./cmd/daedalus-cli
DAE_ENGINE=engine/target/debug/dae-engine ./dae
```

A client built like this calls itself `dev` and takes any engine. The tests that run the real engine use
the one in `engine/target/debug` and are skipped without it, except where `CI` is set.

Both programs have one version, `version` in `engine/Cargo.toml`, and a released client refuses an engine
of another. To release:

1. Change the version there, run `cargo check` in `engine/` so that `Cargo.lock` follows, commit, and push
   the tag `v<version>`. The workflow [`release.yml`](../.github/workflows/release.yml) runs the gates,
   builds the engine on three systems for six targets (`scripts/build-engine.sh`), packs it with the
   client and the licences (`scripts/package.sh`), installs, updates and uses each archive where it
   belongs (`scripts/test-install.sh`), and makes a draft.
2. `scripts/sign-release.sh v<version> --publish`, on the machine that has the release key. No workflow
   has it, and an unsigned release installs nowhere.

The steps run by hand as well. This builds, packs and tries out the Linux archive, with
`pip install ziglang cargo-zigbuild` for the static build:

```sh
scripts/build-engine.sh engines linux/amd64
scripts/package.sh engines dist linux/amd64
go run ./scripts/fakerelease dist scripts/test-install.sh
```

The shell and file calls are the Daedalus terminal daemon's own handlers: `internal/ptyd` is a copy of
the daemon's `ptyd/sidechan` and the packages it needs (`internal/config`, `internal/containment`,
`internal/hooks`, `internal/memcap`, `internal/procenv`, `internal/ptyproc`, `proto/events`,
`proto/procstat`), carried here with their history when the client moved out of the Daedalus
repository. Only the import paths differ. A fix to those handlers on one side is a fix to bring to the
other: the daemon serves the same `exec.run` and `fs.*` on the server's machine.

The packages `netwall`, `cdp`, `page` (with its script `js/page.js`) and `sensitive` below `internal/browser`
come from the Daedalus browser service, `browserd/internal`, and were cut down to what one conversation in a
terminal needs. They have gone their own way since, so a fix on one side has to be brought to the other by
hand.
