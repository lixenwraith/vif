# Contributing

Thanks for helping with vif. This file says what is welcome and how to send it;
how the game is built is in `doc/`, starting at `doc/README.md`.

## Ways to help

- **Report a bug** in an issue: what `vif -version` prints, the platform and how
  vif ran (a terminal, the window, a browser or Android; alone or in a session),
  the steps that show it, and what you expected. A run alone recorded with `-j`
  replays exactly: attach its journal, from `~/.local/state/vif/journal/` on Linux
  and FreeBSD.
- **Write a scenario**: a game mode or level in TOML, played from your own
  configuration with no build. `AGENTS.md` (Building a scenario) says what to read.
- **Take an open item**: the items in `doc/todo.md` whose status is
  `open to contribution` each name their fix, stay in this repository, and are
  judged from their diff and test. List them with
  `grep -n -B3 'Status: open to contribution' doc/todo.md`.
- **Fix a document** that says something the code does not do.

Anything else, a feature, another todo item or a change to how the game plays,
starts as an issue, so that it is agreed before the work begins.

## Making a change

1. Use the Go version `go.mod` declares. `make release` builds `bin/vif`, and
   `make` alone lists the targets (`doc/development.md` §1 and §2).
2. Follow the Working rules in `AGENTS.md`, and the workflow in
   `doc/development.md` §11. `doc/agent-notes.md` holds the traps a change meets.
3. Pass the gates before sending: `go build ./...`, `gofmt -l` on the changed
   files and `go test` on the packages the change touches, plus the rest of
   `AGENTS.md`'s Gates where they apply.
4. Write each commit message as a subject alone, with no body or trailer: the area
   in lowercase and what changed, at most 72 characters
   (`camera: one edge for keys, mouse and touch`), and `docs:` for a change to
   documents alone.
5. Open one pull request for the change, from a branch off the latest `main`, its
   body a short list of what changed, ending `gates passed`.

An agent writing the change reads `AGENTS.md` first.

## Content and license

Send only what you wrote or may license: no copyrighted text, images, music or
sounds, and no other game's or brand's names, characters or look. What you send is
licensed under the repository's BSD-3-Clause license (`LICENSE`).

## Security

Report a vulnerability privately, through the repository's Security tab ("Report a
vulnerability"), never in a public issue.
