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
     other members' nicks from incoming text (`privacy.Scrubber.Redact`)
     before handlers see it.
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
5. **Message text in logs:** logs are local. Text the privacy filter dropped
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
make check        # gofmt check, go vet, go test -race ./...  (run before committing)
make test         # tests with the race detector
make dev-server   # local Ergo IRC server on 127.0.0.1:6667
make dev-run      # bot against the dev server
```

## Conventions

- **Formatting:** standard `gofmt`.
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

## Commits

- Small, focused commits with descriptive messages: say what changed and why.
- Run `make check` first.
- A pre-commit secret scanner may run. If it flags something, change the
  code. Don't add suppression markers.

## Backlog

Status as of 2026-12-12: the code is in a private GitHub repository and
`make check` passes (77.4% statement coverage; `cmd/` and `internal/irctest`
have no tests of their own), but there is no CI, linter or review tooling.
The items below follow the maintainer's other repositories; metrics-proxy is
the Go one to copy from. Items marked **(manual)** need the maintainer: they
happen in a web UI or need credentials. Remove an item once done.

### Code and config

- [ ] **golangci-lint.** Copy metrics-proxy's `.golangci.yml` (standard
  linters plus `gocognit` at 15, which mirrors SonarQube's cognitive
  complexity rule go:S3776, and `bodyclose`). With it, golangci-lint v2.15.0
  currently reports 13 issues:
  - `gocognit` (11): `config.validateChat` (53), `TestClientTLSVerify` (29),
    `irc.Client.handleInternal` (24), `chat.Handler.reply` (22),
    `config.Validate` (20), `TestCommands` (19), `config.loadChat` (18),
    `privacy.Scrubber.Clean` (18), `irc.Client.readLoop` (17), `TestParse`
    (17), `control.Server.handle` (16). SonarQube will flag the same
    functions. Split them in separate commits; `Scrubber.Clean` is a privacy
    filter, so its tests must keep showing what is blocked and what passes.
  - `ineffassign` in `internal/bot/bot_test.go:360` and staticcheck QF1001
    (De Morgan) in `internal/chat/handler_test.go:307`.
- [ ] **Makefile.** Add `lint` (golangci-lint) and `cover` targets, use
  `gofmt -s` in `check` to match CI, and add `lint` to `check`.
- [ ] **Fuzz tests** (optional, metrics-proxy runs them weekly): good targets
  are the IRC message parser and `privacy.Scrubber` `Clean`/`Redact`
  (for example: nothing that contains an identity term or an IP address gets
  through `Clean`).

### CI (`.github/`)

- [ ] **`workflows/ci.yml`**, based on metrics-proxy's:
  - a `test` job with a Go matrix (`go-version-file: go.mod` and `stable`):
    `gofmt -s` check, `go mod verify`, `go vet`,
    `go test -race -covermode=atomic -coverprofile=coverage.out ./...`;
  - the SonarQube Cloud scan in the `stable` run, skipped for fork and
    Dependabot pull requests (no `SONAR_TOKEN` there), with `fetch-depth: 0`;
  - `golangci-lint` and `govulncheck` jobs (versions pinned by hand; Dependabot
    doesn't update them);
  - `push` to main, `pull_request`, a weekly `schedule` and
    `workflow_dispatch`; cancel superseded pull request runs only.
  - Pin actions to commit SHAs (use the newest pins in the other
    repositories, e.g. `sonarqube-scan-action` v8.5.1), use
    `permissions: contents: read` and `persist-credentials: false`.
  - Tests must keep running without real IRC or LLM servers: CI logs on
    GitHub must not contain real endpoints.
- [ ] **`workflows/osv-scanner.yml`**, copied from img-tagger (reusable
  `osv-scanner-reusable.yml` / `-pr.yml` workflows, `-r ./`). Uploading SARIF
  to code scanning in a private repository may need GitHub Code Security;
  check that, and if it isn't available set `upload-sarif: false` so the job
  still fails on findings.
- [ ] **`dependabot.yml`**, copied from metrics-proxy: `gomod` and
  `github-actions`, weekly, 7-day cooldown, actions grouped.
- [ ] **`sonar-project.properties`**: `sonar.organization=juusolatva`,
  `sonar.projectKey=juusolatva_irc-bot` (check the key once the project
  exists), `sonar.sources=.`, `sonar.tests=.`,
  `sonar.test.inclusions=**/*_test.go,internal/irctest/**`,
  `sonar.exclusions=**/*_test.go,internal/irctest/**,dev/**,dist/**`,
  `sonar.go.coverage.reportPaths=coverage.out`. `internal/irctest` is a test
  helper; without this it counts as uncovered production code.
- [ ] **`.codescene/code-health-rules.json`** (llm-bench has one to start
  from).

### Services (manual)

- [ ] **SonarQube Cloud:** create the project in the `juusolatva`
  organization (none exists yet), turn off automatic analysis (CI does the
  analysis), and add `SONAR_TOKEN` as both a repository secret and a
  Dependabot secret. Check that the plan covers a private repository.
- [ ] **CodeScene:** add the repository as a project in CodeScene Cloud.
- [ ] **Gemini Code Assist** and **Sourcery:** enable both GitHub apps for
  this repository (if they are installed for selected repositories only, add
  `irc-bot`). Check that their plans cover private repositories.
- [ ] **Branch protection** on `main` once CI runs: require the test,
  golangci-lint, govulncheck, OSV-Scanner and SonarQube checks.
- [ ] **Status badges** in README.md once the workflows and SonarQube project
  exist (private-repository badges may need a token).
