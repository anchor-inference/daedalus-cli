# The browser

With this component the agent uses web pages as a person does. It opens the page it has just built, clicks
through it, takes a picture, and reads the console and the requests. It also uses sites that a plain
download does not show.

```bash
dae components install browser        # or /components browser in a conversation
```

If Google Chrome, Chromium or Microsoft Edge is on your machine, that program is used and nothing is
downloaded. Otherwise a Chromium is: "Chrome for Testing", the build Google makes of Chrome for such uses.
Either way the agent's browser has a profile of its own. It never sees your bookmarks, your passwords or the
sites you are signed in to.

Say "open localhost:3000 and see why the button does nothing". In the conversation each step is one line:

```
✔ Opened Orders · http://localhost:3000/
✔ Typed into textbox “Search”: “shoes” and 2 more on Orders · http://localhost:3000/
✔ Took a picture of Orders · http://localhost:3000/
```

What the page says goes to the agent; Ctrl+O shows it.

## What you are asked about

| What | When you are asked |
|---|---|
| Opening and reading a page | never, as with `WebFetch` |
| Opening a page of your private network, such as a router | once in a conversation, until you allow that host for good |
| Clicking, typing and the like, and JavaScript in the page | in the modes that ask: the first time on each site of a conversation |
| Agreeing to terms, sending a file, a form that goes to another site | in the modes that ask: each time |
| Sending a sign-in, buying, publishing, deleting or cancelling | always, unless all questions are switched off |

In plan mode pages can be opened and read, and not acted on. On pages of your own machine nothing counts as
buying or deleting: it is your test data.

What a button does is judged by its words, its form and the fields around it. That finds the usual ones, not
all: a page can call its button what it likes, and JavaScript that the agent runs in a page is not read at
all. If the agent works where a mistake is dear, use the mode `ask`.

**Passwords** and the numbers of cards are yours. The agent cannot type into such a field, except on your own
machine, and does not see what is in one, also in a picture. When a page needs you, for a sign-in, a captcha
or a payment, the agent shows you the window and asks; the browser starts again for it, with the same pages
and cookies. Without a screen, over SSH for instance, it says that it cannot go on there.

Your rules hold here as well. A rule for `WebFetch` counts for every page that is opened or read, and one that
denies also for what is done there. `BrowserOpen`, `BrowserRead`, `BrowserAct` and `BrowserEval` can be named
too:

```json
{"permissions": {
  "allow": ["BrowserAct(domain:staging.example.com)", "BrowserOpen(domain:wiki.intern)"],
  "deny": ["WebFetch(domain:*.example.org)"]
}}
```

When a page sends the browser on to another site, the agent gets its title and address at first, and has to
ask for the page under the rules for that site. Only a `BrowserOpen` rule with a domain opens the private
network without a question, not a general one.

## Settings

`/components browser`, or `dae components set browser <key> <value>`:

| Key | Values | |
|---|---|---|
| `browser` | `chrome`, `chromium`, `edge`, `own` | Which program. `own` is the one that is downloaded; after you choose it, install the component again |
| `window` | `off`, `on` | Watch the agent at work |
| `keep` | `off`, `on` | Keep cookies and history for later conversations. One conversation at a time can use them, another gets a clean browser meanwhile |
| `private` | `machine`, `all`, `ask` | Which addresses that are not on the internet open without a question: those of this machine, all, or none |
| `forget` | | Deletes what was kept |

## The network

Everything the browser asks for goes through a proxy inside `dae`, which looks up each name and judges the
address it connects to. Pages of the internet cannot reach your machine or your private network, also not
after one of those was opened, with two exceptions: a link or a sign-in may lead to your machine, as in every
browser, and what is inside TLS cannot be told apart. A name that was on the internet and then leads to your
machine or your network is refused until the browser is started again. Cloud metadata and link-local addresses
are never opened.

On plain http, a server of the private network gets only requests that say which page of your network makes
them, and those for the addresses that the agent opens. An address that you type into the window is not told
apart from one that a page goes to, so let the agent open it.

WebRTC and QUIC, which would go around the proxy, are off.
Because of this, a proxy set in the environment (`HTTPS_PROXY`) is not used. Where the internet can only be
reached through one, the browser reaches only local pages.

What the agent reads of requests has tokens, cookies and passwords cut out.

## Files

Files that pages give are taken without a question. They, and the whole of a page that was too long for one answer, are in `tool-output` in the
data folder for a week. Everything else is in `browser` there: the downloaded Chromium, the kept profile, and
in `temp` the profiles of the conversations that are open. Such a profile is deleted with its conversation. If
`dae` is killed, its watchdog ends the browser and deletes the profile on Linux and macOS; on Windows the
browser ends by itself, and the next one deletes the profile.

`dae components remove browser` deletes all of it.

## Systems

| System | Downloaded |
|---|---|
| Linux x64 and arm64 | yes, with glibc; on Alpine and the like install Chromium with the packages of the system |
| macOS on Apple silicon and Intel | yes |
| Windows x64 | yes |
| Windows on ARM | the build for x64, which Windows 11 runs, only slower: there is none of its own |

The download is about 210 MB and takes 400 to 480 MB on the disk. The version and the digest of each build
are in `internal/browser/install.go`. Chromium's licence and those of what it contains are shown by the browser
itself under `chrome://credits`; its source is at <https://chromium.googlesource.com/chromium/src>.

**Linux.** If libraries are missing, the component says which, with the command that installs them. Ubuntu
since 23.10 lets no program it does not know build the sandbox that keeps a page away from your files. The
component then names one command with `sudo`, which allows it for this Chromium alone. An installed Google
Chrome brings that permission with it. The sandbox is never switched off, so the browser does not run as root.
A Chromium from a snap cannot be used, because it may not write where the profile is.

## For developers

Four tools, `BrowserOpen`, `BrowserRead`, `BrowserAct` and `BrowserEval`, are announced with a line each, about
200 tokens together. Their schemas are about 1,100 tokens, which the agent reads when it uses them.

A page is read as an outline: its text and its controls, each with a reference such as `e14` that the next call
names. At most 12,000 characters stand in an answer. A picture is 1280x800 and reaches only models that take
pictures. The packages below `internal/browser` come from the browser service of Daedalus; what was carried
over, what was left out and why is said at the top of `internal/browser/browser.go`.

The tests drive the Chrome of the machine against pages of their own and are skipped where there is none. Those
of `internal/browser/page` take the program in `DAE_TEST_CHROMIUM` instead, to try a new build.
