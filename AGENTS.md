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
