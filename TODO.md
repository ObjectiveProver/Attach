# To do later

Open ends from the review of December 2026, in the order they seem worth doing. Tick them off or remove them
here when done.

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
