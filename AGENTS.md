# Instructions for coding agents

This repository is public, and the server it builds is in production use.

## Releasing: one way only

- Put a version live **only** with `scripts/release.sh build` followed by
  `scripts/release.sh golive --restart` (README, "Releasing a new version").
- Never write your own deploy, publish or switch script, never retag or replace
  the live image by hand, never layer a binary over an existing image. A
  separate deploy script was used once (0.50.0) and shipped several regressions
  because it skipped the full live suite; it has been removed.
- `release.sh build` refuses uncommitted changes. Raise `serverVersion` in
  `main.go`, commit, then build.
- If `release.sh` cannot do what you need, change `release.sh` (and its README
  section) instead of working around it.
- When `golive` reports a changed tool list, tell the user to refresh the
  ChatGPT connector.

## Testing

- Unit tests are not enough: most bugs here are behaviour of the real Anytype
  instance. Fixtures must look like real REST responses (for example, REST
  reports every file layout as `basic`).
- Live suites write only into the space named by `ANYTYPE_LIVETEST_SPACE_ID`, a
  space no human uses. Never test in a shared or user space.

## Publishing

- The hooks in `.githooks` (`git config core.hooksPath .githooks`) check every
  commit, commit message and push for private data. Never bypass them with
  `--no-verify`; fix the finding or narrow the rule in `scripts/check-private.sh`.
- No object, space or person names, IDs, host paths or session URLs in code,
  docs, tests or commit messages. Use invented placeholders.
- Keep new files readable for the other maintainers (mode 664, not 600).
