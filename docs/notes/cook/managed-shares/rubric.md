# Rubric: managed shares in the devbox dashboard

**Subject:** from the hub's web dashboard, an admin creates shares (empty or from a folder on a box)
and chooses which boxes get which shares, read-write or read-only; boxes follow with no command run
on the box, and everyone can see live which box has which share and in what state.

Score each criterion 0–10. A score under 10 needs a checkable finding (page, viewport, steps, what
you saw). A criterion you could not judge is `null`, never a guess.

| # | Criterion | 10 looks like | 5 looks like |
|---|---|---|---|
| C1 | **Works for real** | On real binaries: create a share from box A's folder, give it to box B, B has the files within seconds with no command on B; edits flow both ways; switching B to read-only stops B's pushes; removing B stops sync and B keeps its files. Every step reflected on the dashboard without a reload. | Most steps work but one needs a reload, a command on the box, or silently does nothing. |
| C2 | **First-timer can do it** | A stranger, given only "make a share from the laptop's project folder and give it to the desktop", finishes in under a minute on a phone without help; the entry point is the first thing the eye lands on; folder and box pickers have type-ahead; a walkthrough covers the job. | They finish, but only after hunting for the control, guessing a path format, or reading help. |
| C3 | **Live visibility** | Shares page and each box card show who has what, mode, path and live state (pending → syncing → error) updating within ~2 s from events; the live map shows a box gaining a share. Errors say what happened and what to do. | State exists but lags, needs refresh, or an error shows raw text. |
| C4 | **Safe** | No path loses or overwrites a file: removal keeps files and says so; assigning into a non-empty unrelated folder refuses with a clear choice; destructive actions confirm, name the target and preselect the safe option; non-admins see the controls locked with how to get access; no tokens or secrets anywhere; no script injection via names or paths. | Safe in the happy path, but one edge (non-empty folder, duplicate names, non-admin, odd path) is unclear or unguarded. |
| C5 | **Phone and projector** | At 390×844 every control is reachable, nothing overlaps or truncates meaningfully, touch targets are comfortable; at 1920×1080 it is readable from across a room. | Usable on one, cramped or tiny on the other. |
| C6 | **Never guess** | Every empty state, wait, error and end state lists labelled next steps with one preselected and marked recommended, plus a way out. | Some states end on a bare message or a spinner with no next step. |

**Hard limits fixes may not break:** existing sync behaviour and data safety; the admin access model
(loopback / tailnet allowlist / token, CSRF and Host checks); hub and client stay lightweight (no
polling loops); older clients keep working; no AI attribution anywhere.

**Evidence every round** (add, never remove):
1. `harness.sh` run on the round's commit: real hub + three real clients (distinct names), the API
   flow transcript with timings (measured), and the files present on each box (measured).
2. The live dashboard from that run, opened by the reviewer in a real browser at 390×844 and
   1920×1080, routes `#/shares`, `#/setup`, `#/` — the reviewer drives the flows themselves.
3. Screenshots the reviewer takes of each step, saved under the round folder.
