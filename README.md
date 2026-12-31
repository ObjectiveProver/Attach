# Attach

Keep programs running in a terminal after it is closed or its connection is
lost, and come back to them exactly where they were left.

```
$ attach work             # start a session called "work" running $SHELL
  ... run something long, then press Ctrl+\ to detach ...
$ attach                  # list sessions
$ attach work             # pick it up again, screen and all
```

Attach is for programs that are started over SSH, take a while (Claude Code,
a build, a REPL, a log tail) and have to survive the laptop going to sleep or
the Wi-Fi dropping. It does that one job: unlike tmux or screen it has no
windows, panes, status bar or prefix key. The terminal stays as it is, so its
own tabs, splits, scrollback, search and copy and paste keep working as
usual.

It is a fork of [abduco](https://github.com/martanne/abduco) by Marc André
Tanner, with these changes:

- **Detaching works in modern programs.** Programs like Claude Code switch
  the terminal to the kitty keyboard protocol, which sends Ctrl+\ as an
  escape sequence. Attach recognises it (and xterm's modifyOtherKeys form)
  instead of only the plain byte, and never inside pasted text.
- **The screen comes back on reattach.** The server keeps the last 1 MiB of
  output and replays it, instead of leaving a blank screen until Ctrl+l is
  pressed. Terminal modes the program had set (bracketed paste, mouse,
  keyboard protocol, alternate screen) are restored too. The bell,
  notifications and clipboard changes are not repeated.
- **Scrollback works.** Sessions use the terminal's normal screen, so
  scrolling up shows their earlier output.
- **The terminal is left clean on detach.** Modes the program enabled are
  switched off again, so the shell that was there before doesn't receive
  garbled keys, and the window title from before attaching comes back (in
  terminals with a title stack, such as xterm). The same reset is done on
  attach, for a terminal whose last client lost its connection and never got
  to do it.
- **It starts the user's shell** when no command is given.
- **One static binary** that runs on any x86-64 Linux, nothing to install
  with it.
- **A session picker** for opening a terminal straight into a session,
  see below.
- **Less to learn.** abduco's `-a`, `-A`, `-c` and `-n` actions are replaced
  by a single `attach name [command]`, and its `-e`, `-f`, `-l`, `-p`, `-q`
  and `-r` options are gone, as are session names given as file paths,
  `config.h` (the defaults are now set at the top of `attach.c`), the
  `./configure` script and support for systems other than Linux (BSD,
  macOS, AIX, Solaris).

## Install

Attach comes as two ready to use files, and installing means copying them:

- `bin/attach`, the program, goes on every machine where sessions run. It
  is a static binary for x86-64 Linux that doesn't depend on any library.
- `attach-picker`, the optional [session picker](#session-picker), goes on
  the machine where the terminal app runs. It is a self-contained binary too,
  in a folder for each platform: `bin/darwin-arm64/` for Apple Silicon Macs,
  `bin/linux-amd64/` for x86-64 Linux.

```
# Install `attach` binary
sudo install -m 0755 bin/attach /usr/local/bin/attach

# Install session picker (on a Mac, or `make install`; use bin/linux-amd64 on Linux)
mkdir -p ~/.local/bin && cp bin/darwin-arm64/attach-picker ~/.local/bin/
```

The manual page (`man attach`) is not part of this: it is installed with
`make install`, see below.

To put Attach on another server, copy the same binary:

```
# Copy the `attach` binary to a temp folder
scp bin/attach my-server:/tmp/attach

# Install it
ssh -t my-server sudo install -m 0755 /tmp/attach /usr/local/bin/attach
```

Check it with `attach -v`. For other CPU architectures (e.g. arm64) build
it on such a machine, see [Build](#build).

For convenience, on Linux `sudo make install` copies both files to
`/usr/local/bin` and adds the manual page (`man attach`), plus zsh completion
when zsh is the user's login shell; `make install PREFIX=$HOME/.local`
installs for the current user only, without `sudo`. On a Mac `make install`,
without `sudo`, copies only the picker, to `~/.local/bin`: `attach` itself
runs only on Linux. It only copies, it never compiles anything, asks before
replacing files that are already installed, and warns when another copy
earlier in `PATH` would run instead. It refuses `sudo` with a folder in the
user's home, which would leave files there that belong to root.
`make uninstall` removes everything again.

## Use

| Command | What it does |
| --- | --- |
| `attach` | List sessions |
| `attach name [command]` | Attach to a session, or create it if there is none |
| Ctrl+\ | Detach, the session keeps running |

Without a command a session runs `$ATTACH_CMD` if it is set, else `$SHELL`.
To run a program directly: `attach claude claude`. The command is only used
when the session is created. Use `attach -- name` for a name that starts with
`-`. Attaching to a session from inside itself is refused, as it would show
its own output without end.

The session list looks like this:

```
Active sessions (on host my-server)
* Fri    2026-12-19 10:12:40    4242    work
+ Fri    2026-12-19 09:58:02    4107    build
  Fri    2026-12-19 09:30:15    3920    notes
```

`*` means someone is attached right now. `+` means the program has ended
while nobody was attached; attaching shows its last output and returns its
exit status. The number is the session's process id. `?`, with a `-` in place
of that number, means the session didn't answer within two seconds: it is
stopped or stuck.

Sessions are kept in `~/.attach` (set `ATTACH_SOCKET_DIR` to move them).
Inside a session, `$ATTACH_SESSION` holds its name. `man attach` has the
details.

If a client takes no output at all, because its connection was lost and
nobody noticed yet, a program that keeps writing waits for it for 10 seconds,
then the client is disconnected and the program goes on. Attaching from
elsewhere works at any time. Likewise, pasting a lot into a program that
isn't reading holds up neither the session nor Ctrl+\ (up to about 1 MiB,
past that the paste waits in the terminal and so does the key).

### Things to Fix Later

- On reattach, the replay of earlier output is added to the terminal's
  scrollback again, so long sessions appear there more than once.
- If the window size changed while detached, replayed lines can wrap
  differently until the program redraws.
- A session survives the network dropping and its user logging out (unless
  systemd is set to kill a user's processes on logout, `KillUserProcesses`),
  but not the machine rebooting.

## Session picker

`attach-picker` opens every new terminal window straight into a list of the
sessions on several machines:

```
 ❯ filter, or type host:name, host or :name
 ──────────────────────────────────────────────────────────────────
  claude-vm
    claude                                  attached  Dec 19 18:01
    main                                              Dec 19 09:30
  my-server
▌   work                                              Dec 18 09:12
    build                                     exited  Dec 17 22:40
  old-box                                                  ssh failed

 → my-server:work
 ──────────────────────────────────────────────────────────────────
 Enter Attach or create session · Tab Autocomplete · Ctrl+r Refresh · Esc Skip
```

Sessions are listed under their host, most recently used first, with
when they started (in the host's time) and whether another terminal is
attached to them. Hosts are asked all at once and fill in as they answer;
one that can't be reached or doesn't run `attach` stays in the list,
dimmed, with the reason. Typing filters the list (fuzzy, like fzf), and
the line under it always says what Enter will open.

- **Enter** attaches to the highlighted session. On a host, it opens that
  host's `main` session, creating it if needed.
- To **open another**, type `host:name` and press Enter; it's created if
  needed. A bare `host` (or `host:`) opens that host's `main` session, and
  `:name` goes to the first host in the list. The host can be any SSH
  destination, listed or not. Which ones are listed is set in a
  [config file](#config-file); without one, those used before are.
- Enter picks a highlighted match first, except for a host typed in full:
  a listed one, an alias from `~/.ssh/config` (a `Host` entry with its
  own `HostName`), or a name that resolves (`/etc/hosts`, DNS, Tailscale's
  MagicDNS...). For any other host that matches a listed session, such as
  one only reachable through a jump host, end it with `:`, e.g. `box.lan:`.
- **Ctrl+o** opens exactly what was typed, to create a session whose name
  matches another: with `box:work` in the list, `box:wor` and Enter opens
  `box:work`, and Ctrl+o creates `box:wor`.
- Pressed before the hosts have answered, Enter waits for them if what it
  opens depends on it. Any other key takes it back.
- **Tab** copies the highlighted entry into the filter, to edit it into
  a new `host:name`.
- **Up/Down** (or Ctrl+p/Ctrl+n) and Page Up/Down move, **Ctrl+r** asks
  the hosts again.
- **Detaching** brings the list back, so the window stays open. The window or
  tab title follows: it is `attach` while the list is shown, and `host:name`
  in a session until a program there (such as the shell's prompt) sets its
  own.
- **Ctrl+l** goes back to the last session opened in that window, whether it
  was detached from or its connection was lost, as when the laptop's lid was
  closed. In the second case the list comes back with `no connection to
  my-server:work · Ctrl+l Reconnect`; if the network isn't up yet, the same
  key tries again. The line under the list keeps offering it, also while
  something is typed. A session that has ended isn't created again.
- **Esc** (or Ctrl+c) starts a normal shell instead.

The picker runs on the machine where the terminal app runs (macOS on Apple
Silicon, or x86-64 Linux) and reaches the others over SSH. It needs:

- `attach` installed on the machines where the sessions run.
- SSH logins with keys (no password prompts) to the remote machines.

Copy the binary to the terminal's machine (see [Install](#install)), e.g. to
`~/.local/bin/attach-picker`, and make it the terminal's startup command. It
needs no configuration: what is typed goes to `ssh` as is, so `my-server` or
`my-server:work` connects just like `ssh my-server` would, aliases from
`~/.ssh/config` included. The picker only uses the terminal theme's 16
colors, its default foreground and background, and bold or dim text, so it
matches the theme and follows theme changes.

Names of hosts are SSH destinations, and `local` is the terminal's machine
(Linux only, as that's where `attach` runs). A host that doesn't connect
within 3 seconds, asks for a password or doesn't have `attach` is shown as
failed, and `:name` goes to the first host, in the order listed, that
answered. Sessions are started with a login shell (`$SHELL -l`) on the target
machine. The `main` name used for a bare host is set at the top of
`picker/main.go`.

### Config file

`~/.config/attach-picker/config` (or under `$XDG_CONFIG_HOME`), on the machine
where the picker runs, has the hosts to list and where new sessions start on
them:

```
version 2

# host or host:session     directory to start in
my-server
claude-vm                  ~/projects
claude-vm:attach           ~/projects/attach
build-box                  /srv/my app
```

`attach-picker --check-config` checks it: it prints the lines that are wrong,
and exits with 0 only if there are none. If there is no file yet, or it is of
an older version, the command shows what the file would be with the hosts
listed so far, and writes it after asking. Comments and existing lines are
kept.

- **Hosts:** the list has the hosts in the file, in that order, and no
  others. Another host can still be opened by typing it, but isn't added to
  the list. Hosts given as arguments (`attach-picker my-server`) replace those
  of the file for that picker.
- **Directories:** a line for `host:session` applies to that session, one for
  the host to all its others. Without a directory a session starts in the home
  on its host, `local` ones where the picker was started. The same happens if
  the directory doesn't exist there. It only matters when the session is
  created: one that exists stays where it is.
- A directory starts with `/` or `~/`, the home on the session's host. It is
  the rest of the line as it is, spaces included, without quotes.
- The file is read when the picker starts, on Ctrl+r and when a session is
  left. A line that is wrong is skipped, and the first one is reported under
  the list.
- **Version:** the number is that of the file's format, not of Attach. A file
  without it is version 1, which only had directories: these apply, but the
  hosts are listed as without a file until it is updated. A file with a newer
  version than the picker knows isn't used at all.

### Without a config file

Every host where a session is opened is then remembered, in
`~/.local/state/attach-picker/hosts` (or under `$XDG_STATE_HOME`), and listed
with its sessions in every picker from then on: in new tabs right away, and
in the same one after detaching or when the session ends. A host that can't
be listed on return from its first session (a typo, say) isn't kept. To
forget a host, delete its line from that file.

Hosts given as arguments, or in `ATTACH_HOSTS="my-server claude-vm"` if there
are none, come before the remembered ones. Ghostty doesn't start the picker
through the shell, so `ATTACH_HOSTS` set in `~/.zshrc` doesn't reach it. With
neither, the list starts with `local` if `attach` runs on the terminal's
machine (Linux).

### Ghostty

Open Ghostty's config file (Cmd+, on macOS) and add:

```
command = /Users/<user>/.local/bin/attach-picker
```

Then reload the config (Cmd+Shift+, on macOS) or restart Ghostty. Every
new window, tab and split now opens the picker. To get it only in the
first window when Ghostty starts, and a plain shell in the others, use
`initial-command` instead of `command`.

Things that matter here:

- **Keep the name `attach-picker`.** Don't install the picker as `attach`:
  the picker runs `attach` itself to list `local` sessions, and it would end
  up running itself in a loop. (The picker detects this and leaves `local`
  out, or, if `local` is an argument or in `ATTACH_HOSTS`, says so and starts
  a shell.)
- **Use the full path.** Ghostty doesn't start the command through a login
  shell, so `~` and the shell's `PATH` aren't available. The picker itself
  adds `/opt/homebrew/bin`, `/usr/local/bin` and `~/.local/bin` to its `PATH`
  to find `attach` and `ssh`, and passes it on to the shell Esc opens.

Other terminals have the same kind of setting, e.g. `shell` in kitty or
`terminal.shell` in Alacritty.

## Build

Building needs `make`, a C compiler and musl, e.g. on Debian or Ubuntu:

```
sudo apt install build-essential musl-tools
make
```

This writes the static binary to `bin/attach`. musl is used instead of the
system's glibc because a static glibc binary still loads system libraries
at runtime to look up users. The binary is built hardened (stack
protector, position independent, read-only relocations), and with checks
that stop it at a number that overflows or an index outside of its array,
rather than let it go on with corrupted memory.

To change defaults such as the detach key or the replay buffer size
(`REPLAY_BUFFER_SIZE`, 0 turns replay off), edit the settings at the top
of `attach.c` and run `make` again.

The session picker is written in Go (`picker/`) with nothing but its standard
library, so [Go](https://go.dev/dl/) is all it needs to build:

```
make picker
```

This builds `bin/darwin-arm64/attach-picker` and
`bin/linux-amd64/attach-picker`, both without cgo, so any machine with
Go builds both. Add a platform to `PICKER_PLATFORMS` in the `Makefile`
to build more.

`make build` builds everything: `attach` and the picker for each platform.

For development:

- `make debug` builds `./attach` with debug output: run
  `./attach debug [command] 2> server-log`, detach, then
  `./attach debug 2> client-log` to see the traffic between client and
  server (the first log also holds the creating client's lines).
- `make test` runs the test suite against `bin/attach`. It needs a
  terminal whose input stays open, and uses its own temporary session
  folder. Run under `script` with its input from `/dev/null`, the attached
  awk test fails with a `^@`: see the note at the top of `testsuite.sh`.
  It runs the picker's Go tests first (`make test-picker` runs only
  those), the inputs kept from fuzzing (`make test-corpus`), and sessions
  in which memory runs out, calls fail or do only a part, and signals arrive
  at bad moments (`make test-faults`, needs Linux). On Linux the picker's
  tests also run it in a terminal of its own, with scripts in place of `ssh`
  and the shell.
- `make check` looks for mistakes in the C code: the warnings of GCC and
  clang (the sources have none), the analyzers of both, and the test suite on
  a build that stops at memory errors and undefined behaviour. It needs both
  compilers and, as `make test`, a terminal whose input stays open.
- `make fuzz` feeds random input to the parsers for a minute and needs
  clang. Worth running after changing `replay.c`, the search for the
  detach key or how packets are read; `FUZZ_TIME=600` runs it for longer.
  An input that breaks something is left in `fuzz/out`; copy it to
  `fuzz/corpus/<target>` for `make test` to try it from then on.

## License

ISC, see [LICENSE](LICENSE). Copyright (c) 2013-2018 Marc André Tanner
(abduco) and (c) 2026 Jaime Hernandez (Attach). The picker's fuzzy matching
comes from [fuzzy](https://github.com/sahilm/fuzzy), Copyright (c) 2017 Sahil
Muthoo, under the MIT license in `picker/fuzzy.go`.
