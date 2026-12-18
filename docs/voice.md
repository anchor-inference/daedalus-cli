# Voice input

You speak, and your words stand in the prompt, where you can change them before you send them. A speech engine
on your machine does it. Nothing you say is sent anywhere, and no recording is kept.

It is not a part of the usual installation, because the engine and its model take 0.8 GB on the disk:

```bash
dae components install voice
```

`/components` in a conversation does the same, and shows how far it is.

## Speaking

| Key | What it does |
|---|---|
| `ctrl+space`, on a Mac `ctrl+q` | begins to listen, and ends it when pressed again |
| the same key held down | listens until you let go |
| `enter` | ends it, and puts the words at the cursor |
| `esc`, `ctrl+c` | throws away what you said |

`/voice` begins and ends it as well. A line above the prompt shows how loud you are, for how long you have been
speaking, and what was understood so far. The words come at every pause, and every three seconds or so where you
make none; the last of them may still change with what follows. You can be quiet for as long as you like: only
you end it.

When you have ended, the rest of the words follow after a moment. They are put at the cursor and wait there. They
are sent at once only if you switch that on.

While you speak, the questions of the agent wait.

## Settings

They are in `/components voice`, or in a shell as `dae components set voice <key> <value>`.

| Setting | Key | Values |
|---|---|---|
| Enabled | `enabled` | `on`, `off` |
| Model | `model` | `parakeet-redux`, `parakeet-ultra`, `fast-conformer`, `nemotron` |
| Language | `language` | `auto`, or a code such as `en`, `ru`, `ja-JP`; only for `nemotron` |
| Key | `key` | `ctrl+space`, `ctrl+q`, `alt+r`, `f8`, `f9`, `f10` |
| Send at once | `send` | `off`, `on` |
| Microphone | `microphone` | the one of the system, or one of yours; Linux and Windows |

Any other key can be given to the action `voice:pushToTalk` in `keybindings.json` (`/keybindings`).

**Try it**, or `/voice test`, listens once and shows how loud you are, what was understood and how long that took.
It leaves the prompt alone.

## The models

| Model | Download | Memory | Languages | Phrase of 9 seconds | Licence |
|---|---|---|---|---|---|
| Parakeet Redux, the standard one | 328 MB | 0.9 GB | 25 of Europe | 2.8 s | CC-BY-4.0, Moondream after NVIDIA |
| Parakeet Ultra, hears best | 487 MB | 0.9 GB | the same 25 | 2.5 s | CC-BY-4.0, Moondream after NVIDIA |
| Fast Conformer, the quickest | 107 MB | 0.3 GB | 10 | 1.1 s | CC-BY-4.0, NVIDIA |
| Nemotron 3.5, the most languages | 475 MB | 1 GB | 28, also Chinese, Japanese, Korean, Hindi, Arabic, Turkish and Vietnamese | 4 s | OpenMDW-1.1, NVIDIA |

The times are from a processor of 16 threads that had other work as well, and are for the whole phrase at once.
Most of that is the loading of the model: it is in memory only for the seconds in which something is recognised,
and nothing runs while you are silent or do not use it.

All of them hear by themselves which language you speak. The first three cannot be told one; Nemotron can, which
helps if it takes yours for another. Fast Conformer mishears more, and leaves out commas and full stops in short
phrases.

Another model is downloaded in the background when you choose it, and until then one that is there is used. All
of them stay; **Delete unused models** gives the room back.

The engine is [sherpa-onnx](https://github.com/k2-fsa/sherpa-onnx) (Apache-2.0) with ONNX Runtime (MIT), in the
programs its authors build. They and the models come from its releases on GitHub, and each file is compared with
a digest that is a part of `dae`.

## The microphone

**Linux.** `dae` records with `parec`, `pw-record` or `arecord`, the first that is there. If there is none, install
`pulseaudio-utils`, `pipewire-bin` or `alsa-utils`. Another microphone than that of the system can be chosen if
`pactl` is there too. The engine needs glibc, so there is no voice input on Alpine.

**macOS.** The system asks once whether your terminal may use the microphone, because the terminal is the program
it knows. If you said no, allow it in System Settings, Privacy & Security, Microphone, and open the terminal
again. The microphone is the one chosen in the system's sound settings.

**Windows.** Desktop apps need the permission in Settings, Privacy & security, Microphone. Voice input works in
`dae` for Windows. In WSL it is that of Linux, with the sound server WSL brings.

**Over SSH** there is no microphone: the one beside you belongs to the other machine. Run `dae` where you speak, and
[connect it](server.md) to the server if the work is there. If you forward a PulseAudio server of your own and set
`PULSE_SERVER`, it is used.

A level line that stays flat, or the words "Nothing but silence", mean that the microphone is muted, another one is
chosen, or the terminal may not use it.

## What is kept

Nothing of a recording. On Linux it never touches the disk. On macOS and Windows it goes through a file in your
temporary folder that only you can read, and that is deleted as soon as its words are there; one that was left
because `dae` was killed is deleted the next time you speak, once it is an hour old.

`dae components remove voice` deletes the engine and the models. The settings stay.
