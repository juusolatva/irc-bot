# AGENTS.md

Guidance for AI coding agents working in this repository. Read README.md for
what the bot does; this file covers how to work on it.

## Project in one paragraph

An IRC bot in Go that acts as a selective chatbot on one channel, using a
local language model through an OpenAI-compatible API (LM Studio, Ollama).
It is built for anonymous channels (IRCnet `+a`). **Its defining requirement
is that it never reveals its own nick, host, IP or machine, and never refers
to anyone by nick.** Most design decisions follow from that.

## Hard rules

- **Go only.** Don't add JavaScript or TypeScript, Node tooling, or
  web-frontend GUI stacks (Electron, Tauri, Wails). A future GUI is a separate
  native program talking to the control socket.
- **Linux is the target platform.** Windows may come later; macOS and BSD are
  out of scope.
- **Don't add dependencies lightly.** The only dependency is
  `github.com/BurntSushi/toml`. The IRC client is written in-house on purpose:
  libraries tend to answer CTCP VERSION and similar requests automatically.
- **No personal details in the repository.** It may be published. Keep real
  hosts, LAN addresses, login names and home paths out of committed files and
  commit messages. Real endpoints go in git-ignored `*.local.toml` files
  (e.g. `dev/config.dev.local.toml`, which `make dev-run` prefers). Use
  reserved example addresses in tests and examples: `192.0.2.x`,
  `198.51.100.x`, `*.example.test`.
- **Don't send requests to the maintainer's LLM servers without asking.** One
  of them may be running benchmarks.
- **Never weaken a privacy invariant (below) to make a feature or test pass.**
  If a feature seems to need it, stop and ask.

## Privacy invariants

These are enforced in code and covered by tests. Keep them that way.

1. **The model never learns identities.**
   - `bot.Event` has no sender field. Don't add one.
   - `bot.onPrivmsg` removes the bot's nicks, host and server names, and
     nicks of members, senders and people seen in the last 24 hours from
     incoming text (`privacy.Scrubber.Redact`) before handlers see it.
     Formatting and invisible characters are stripped first, so they can't
     hide a nick. The bot's own nicks are found inside longer words too,
     except nicks of one or two characters, which match only as whole words.
   - Messages received before the member list is complete are ignored, except
     on anonymous channels.
   - The prompt (`internal/chat/prompt.go`, texts in `internal/chat/prompts/`)
     never contains the nick, server, channel members or connection details.
     `prompts/rules.txt` is compiled in and not configurable at runtime;
     `TestPromptFiles` checks that its privacy rules are still there. Config validation rejects a
     `chat.persona` or `chat.instructions` that contains the nick.
2. **Everything sent to the channel goes through `bot.Say`.** It runs
   `privacy.Scrubber.Clean`, which normalises the text to one line and drops
   messages containing identity terms or IP addresses. Never call
   `irc.Client.Privmsg` on the channel from anywhere else.
3. **The IRC layer is silent.**
   - It never answers CTCP, private messages or notices.
   - The only protocol replies are registration (including the user mode
     `+i` request and query), PONG and keepalive PING.
   - It sends an empty QUIT message.
   - It sets user mode `+i`. `irc.Client.Invisible` reports whether the
     server has confirmed it; the bot joins only after that, and the client
     sets `+i` again if it is removed.
4. **Wake words must not overlap the nick.** Config validation rejects this,
   because people say wake words openly.
5. **Message text in logs:** logs are local. Passwords and channel keys are
   never logged (`irc.logLine`). Text the privacy filter dropped
   is logged only at debug level.
6. **The model is told not to claim to be human** when asked directly.
   Admitting it is a bot reveals nothing about its identity. This rule is
   always added to the prompt, even with a custom persona.

## Layout

```
cmd/ircbot/        daemon: wires config, bot, chat and control; SIGHUP reloads
cmd/ircbotctl/     CLI for the control socket
internal/irc/      protocol: parse/encode, client, flood control, reconnect, nick fallback
internal/bot/      channel join/rejoin, member tracking, event dispatch, Say()
internal/privacy/  Clean (outgoing) and Redact (incoming) filters
internal/chat/     chatbot: history, reply gate, prompts, reply cleanup, timing
internal/chat/prompts/  prompt texts (*.txt, embedded with go:embed)
internal/llm/      OpenAI-compatible client, backend failover, reasoning stripping
internal/control/  Unix socket, line-delimited JSON protocol
internal/config/   TOML config, defaults, validation (unknown keys are errors)
internal/irctest/  scripted fake IRC server for tests
dev/               local Ergo server (docker compose) and dev config
contrib/           systemd user unit
```

## Commands

```sh
make build        # bin/ircbot, bin/ircbotctl
make check        # golangci-lint, gofmt -s check, go vet, go test -race ./...  (run before committing)
make test         # tests with the race detector
make lint         # golangci-lint v2 (.golangci.yml: standard linters, gocognit at 15, bodyclose)
make cover        # tests with coverage.out (the SonarQube format) and the total
make dev-server   # local Ergo IRC server on 127.0.0.1:6667
make dev-run      # bot against the dev server
```

## Conventions

- **Formatting:** `gofmt -s`.
- **Complexity:** keep functions, tests included, at a cognitive complexity
  of 15 or less. `gocognit` in `make lint` enforces it locally and mirrors
  SonarQube's go:S3776; split a function rather than raising the limit.
- **Logging:** `log/slog` with key-value pairs. Use `component` to tag
  subsystems.
- **Errors:** sentinel errors where callers branch on them (`bot.ErrFiltered`,
  `bot.ErrListenOnly`, `irc.ErrNotConnected`). Wrap with `%w`.
- **Concurrency:**
  - `irc.Handler` callbacks run on the read goroutine and must not block.
  - `bot.Handler`s get events in order from one dispatcher goroutine.
  - The chat handler runs model calls in its own goroutine, one reply at a
    time.
- **Making code testable:** time, randomness and sleeping are injectable
  fields (`now`, `rand`, `sleep`) rather than globals. Use them in tests
  instead of real delays.
- **Config:** a new option needs:
  - a default in `config.Default()` (or `defaultChat` / `defaultLLM`)
  - validation
  - documentation in `config.example.toml`

  `TestExampleConfigIsValid` keeps the example loadable. `[chat]` and `[llm]`
  can be reloaded at runtime; other sections need a restart.
- **Language:** user-facing chat text is Finnish-first: the persona, the
  prompts and the test conversations. Code, comments and logs are in English.

## Testing

- **Unit tests** sit next to the code.
- **IRC behaviour:** use `internal/irctest`, which provides a fake server and
  `Expect`, `ExpectNothing` and `WaitFor`.
- **Model calls:** use `httptest` fake servers. Unit tests never call real
  LLM servers.
- **Always run with `-race`.** For anything with goroutines and timing, also
  run it repeatedly (`go test -count=50 -race -run Name`) before trusting it.
- **Privacy behaviour changes need tests.** Show both what is blocked and
  what still gets through, so false positives are visible.

## CodeScene

If the CodeScene MCP tools are available:

- After changing code, run `code_health_review` on the changed files. If Code
  Health drops, fix the issues, run the review again, and use
  `code_health_score` to confirm the result.
- Before finishing, run `pre_commit_code_health_safeguard` and only stop when
  it passes.

## Commits

- Small, focused commits with descriptive messages: say what changed and why.
- Run `make check` first.
- A pre-commit secret scanner may run. If it flags something, change the
  code. Don't add suppression markers.

## Releases

Pushing a tag and publishing a release are public: do either only when the
user asks. Tag a commit on `main` whose CI passed:
`git tag -s vX.Y.Z -m vX.Y.Z origin/main && git push origin vX.Y.Z`.

- `workflows/release.yml` builds on a native runner per architecture (Linux
  amd64 and arm64) with the latest stable Go. A package holds `ircbot`,
  `ircbotctl`, `config.example.toml`, `ircbot.service`, `README.md` and
  `LICENSE`. The workflow checks the version and commit in the unpacked
  binaries and that the bot starts and answers `ircbotctl status`. It doesn't
  run the test suite.
- That start uses the example config with the IRC server replaced by a closed
  local port and `warm_up` off. Keep it that way: CI must never contact real
  IRC or LLM servers.
- The release job then drafts a release with the packages, one
  `<package>.sha256` file each (never a combined `SHA256SUMS`), build
  provenance attestations and generated notes. A tag with a suffix
  (`v0.2.0-rc.1`) is marked as a prerelease. The job holds write permissions,
  so it must never run a built binary.
- The tag must be signed with a key on the tagger's GitHub account, be on
  `main` and be a full version. Go stamps the version from the tag, so v2 and
  later first need a `/v2` module path in `go.mod`.
- A failed run drafts nothing. Fix the cause and release the next version, or
  delete the tag and tag again. Review a finished draft before publishing it.

## Backlog

Status as of 2026-12-24: the repository is public on GitHub. `make check`
passes, golangci-lint included (about 94% statement coverage with
`make cover`; `internal/irctest` has no tests of its own). SonarQube Cloud analysis
runs in CI and the project has no open issues. Pull requests get reviews
from CodeScene, Sourcery and Gemini Code Assist.

### CI (`.github/`)

What runs, so changes keep it consistent:

- `workflows/ci.yml`: `test` (Go from `go.mod` and `stable`: `gofmt -s`,
  `go mod verify`, `go vet`, `go test -race` with coverage),
  `golangci-lint`, `govulncheck`, and `sonarqube`, which scans with the
  coverage from the `stable` run and is skipped with a warning whenever
  `SONAR_TOKEN` is unavailable: on fork or Dependabot pull requests, or if
  the secret is unset (don't add it as a Dependabot secret). Runs on
  pushes to main, pull requests, weekly and by hand.
  golangci-lint and govulncheck versions are pinned by hand; Dependabot
  doesn't update them. Tests must keep running without real IRC or LLM
  servers: CI logs on GitHub must not contain real endpoints.
- `workflows/osv-scanner.yml`: OSV-Scanner on pushes, pull requests and
  weekly. Results go to GitHub code scanning; fork pull requests can't
  upload, but their scan still fails on findings.
- `workflows/release.yml`: see "Releases" below. Pull requests that change it
  run its builds and checks, not the release job.
- `dependabot.yml`: Go modules and actions, weekly, 7-day cooldown.
- `sonar-project.properties`: `internal/irctest` counts as test code.

Left out on purpose; don't add them without asking:

- a CodeScene rules file (`.codescene/code-health-rules.json`): the default
  rules are used unless a rule really needs changing;
- required status checks: the `main` ruleset only blocks deleting the branch
  and force pushes.

### Later

- [ ] **Fuzz tests** (metrics-proxy runs them weekly): good targets are the
  IRC message parser and `privacy.Scrubber` `Clean`/`Redact` (for example:
  nothing that contains an identity term or an IP address gets through
  `Clean`).
