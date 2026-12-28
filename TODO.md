# To do later

Open ends from the review of December 2026, in the order they seem worth doing. Tick them off or remove them
here when done.

## Robustness

- [ ] **Test failure paths:** running out of memory, writes that fail or are cut short, signals at bad moments.
      Fuzzing covers the parsers but none of this. Known case: without memory the server drops input silently
      (`server_write_pty` in `server.c`).
- [ ] **Time limit for the session list.** `attach` waits for every server to answer, so a stuck one hangs the
      list for all (`session_exists` in `attach.c`). The causes found are fixed, but servers started before
      that keep running the old code until their session ends.
- [ ] **Strict compiler warnings.** `-Wconversion -Wsign-conversion -Wshadow -Wstrict-prototypes` and the like
      gave 75, mostly number conversions. Fix them, then add a `make check` with those warnings, the GCC and
      Clang analyzers, and the suite on a build with sanitizers.

## Behaviour

- [ ] **Names that always resolve.** Some networks' DNS answers for any name. The picker then takes what is
      typed for a host, so `work` and Enter would open the host `work` instead of the highlighted session. The
      hint shows it before. Seen in the code (`resolves` in `picker/hosts.go`), not reproduced.
- [ ] **Attaching to a session through another one** (A inside B inside A) still loops. Only attaching to a
      session directly from inside itself is refused (`session_is_own` in `attach.c`).
- [ ] **Start time after SIGUSR1.** The list shows when the socket was created again, not when the session
      started.
- [ ] **Scrollback repeated on reattach.** The replay adds earlier output to the terminal's scrollback again.
      Needs a design decision first, as the replay is also what restores the screen.
- [ ] **Replayed lines wrap differently** if the window size changed while detached, until the program redraws.

Sessions don't survive a reboot. That comes with the design, there is no plan to change it.

## To check outside the VM

- [ ] **The picker on macOS.** `bin/darwin-arm64/attach-picker` is only built on the VM, never run there, and the
      tests that run it in a terminal are for Linux. Its own terminal code has a part for macOS
      (`picker/terminal_darwin.go`). Check the list, the arrow keys, Enter, Ctrl+O, pasting a `host:name`,
      resizing the window, typing right after Enter (it goes to the session), detaching, Ctrl+C while ssh
      connects, that Esc leaves a shell that works normally, and that `--check-config` asks before it writes.
