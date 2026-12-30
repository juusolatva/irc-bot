# ircbot

[![CI](https://github.com/juusolatva/irc-bot/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/juusolatva/irc-bot/actions/workflows/ci.yml)
[![Quality Gate Status](https://sonarcloud.io/api/project_badges/measure?project=juusolatva_irc-bot&metric=alert_status)](https://sonarcloud.io/summary/new_code?id=juusolatva_irc-bot)
[![CodeScene Average Code Health](https://codescene.io/projects/89038/status-badges/average-code-health)](https://codescene.io/projects/89038)
[![Coverage](https://sonarcloud.io/api/project_badges/measure?project=juusolatva_irc-bot&metric=coverage)](https://sonarcloud.io/summary/new_code?id=juusolatva_irc-bot)
[![Go version](https://img.shields.io/github/go-mod/go-version/juusolatva/irc-bot)](go.mod)

An IRC bot framework in Go, built to become a selective chatbot on a single
channel using a local language model through an OpenAI-compatible API
(LM Studio, Ollama). It is designed for anonymous channels such as IRCnet's
`+a` channels: the bot never refers to anyone by nick and never reveals its
own nick or anything about its connection.

**Status:** the IRC framework and the chatbot both work. The bot speaks mainly Finnish and switches to English when the conversation is in English.

## Privacy design

The bot is meant to be an anonymous voice on the channel, so its persona must
not be linkable to its nick, host or the machine it runs on. This is enforced
in layers:

1. **Handlers and the language model never see identities.** Channel events (`bot.Event`) carry only
   the text and a timestamp, with no sender nick, user or host. The bot's own
   nicks, its host and server names, and other members' nicks are also
   removed from the message text itself, so the model doesn't learn them even
   when people write them. The language
   model therefore can't learn or repeat anyone's identity, and it behaves the
   same on anonymous and ordinary channels.
2. **Everything sent passes the privacy filter** (`internal/privacy`). The
   message is dropped if it contains:
   - the bot's configured and current nick, the alternative nicks, and the
     username and real name (unless they are the generic defaults)
   - the server name, and the `user@host` the server reports back to the bot
     at registration and on join
   - this machine's host name and your login name
   - any IPv4 or IPv6 address
   - any `extra_terms` from the config

   Terms of one or two characters are matched only as whole words.

   Other members' nicks are dropped, redacted or allowed, depending on
   `member_nick_policy`. This includes people seen on the channel in the last
   24 hours. Nicks of four or more characters are also recognised with common
   Finnish endings ("Pekkalle"), but not when the stem changes ("Pekalle"). The filter also turns text into one safe line: it
   removes control, formatting and CTCP characters, and strips a leading `/`
   or `!`.
3. **The connection is quiet.**
   - The bot never answers CTCP requests (VERSION would reveal the software,
     TIME the timezone).
   - It ignores private messages: answering them could link the nick to the
     channel persona.
   - It never replies to notices.
   - It sets user mode `+i` (invisible), so wildcard searches such as
     `/whois *.fi` or `/who *` don't list it. It joins the channel only after
     the server confirms `+i`, and sets it again if it is ever removed.
   - It sends an empty QUIT message.
   - It uses a generic username and real name by default.
   - It stays on one channel only.

What the bot can't hide: the IP address or host name the server sees. IRCnet
doesn't mask hosts, so anyone who knows the nick can WHOIS it. Keep the nick
unguessable, and don't run `identd` on the host.

## Build and test

Requires Go 1.27.5 or newer (see go.mod). Linux is the supported platform.
`make check` and `make lint` also need
[golangci-lint](https://golangci-lint.run) v2.

```sh
make build        # bin/ircbot and bin/ircbotctl
make check        # golangci-lint, gofmt -s, go vet, tests with the race detector
make cover        # tests with a coverage report (coverage.out)
```

## Configure and run

```sh
cp config.example.toml config.toml && chmod 600 config.toml
$EDITOR config.toml
./bin/ircbot -config config.toml
```

`config.example.toml` documents every option. Unknown keys are reported as
errors. A server password and channel key can be given with the
`IRCBOT_SERVER_PASSWORD` and `IRCBOT_CHANNEL_KEY` environment variables
instead of the file.

The bot starts in **listen-only mode** (`bot.listen_only = true`): it logs
what it would say without sending anything.

To run the bot in the background as a systemd user service, see
`contrib/ircbot.service` (in release packages, `ircbot.service`).

## Running on another machine

[Releases](https://github.com/juusolatva/irc-bot/releases) have static
packages for Linux (`linux-amd64`, `linux-arm64`) with `ircbot`, `ircbotctl`,
the example config and the systemd unit; no Go is needed. Each package has its
own `.sha256` file. Check a download and unpack it:

```sh
sha256sum -c ircbot-<version>-linux-amd64.tar.gz.sha256
gh attestation verify ircbot-<version>-linux-amd64.tar.gz --repo juusolatva/irc-bot
tar xzf ircbot-<version>-linux-amd64.tar.gz && cd ircbot-<version>-linux-amd64
```

To run unreleased code instead, `make dist` builds
`dist/ircbot-linux-amd64.tar.gz` from the checkout; copy it to the machine and
unpack it the same way. Then, in the unpacked directory:

```sh
cp config.example.toml config.toml && chmod 600 config.toml && $EDITOR config.toml
tmux new -s ircbot
./ircbot -config config.toml 2>&1 | tee -a ircbot.log
# detach: Ctrl+b d    reattach: tmux attach -t ircbot
```

Control it from another shell on the same machine with
`./ircbotctl -config config.toml status` (reading the socket path from the
config file avoids surprises when `XDG_RUNTIME_DIR` differs between shells).

## Control

`ircbotctl` talks to the running bot through a Unix socket (default
`$XDG_RUNTIME_DIR/ircbot/control.sock`). Only your user can access it, and
no network port is opened. The socket's directory must belong to you and not
be writable by others, or the bot refuses to start.

```sh
ircbotctl status
ircbotctl say "moi kaikille"
ircbotctl listen-only off
ircbotctl chat on|off
ircbotctl reload
```

The protocol is newline-delimited JSON (see `internal/control/control.go`),
so a GUI or other tool can be written separately in any language and connect
to the same socket.

## Local test server

`dev/docker-compose.yml` runs an [Ergo](https://ergo.chat) IRC server on
`127.0.0.1:6667`:

```sh
make dev-server   # start Ergo
make dev-run      # run the bot with dev/config.dev.toml (channel #testi)
```

Then connect with any IRC client to `127.0.0.1:6667` and join `#testi`.
Ergo has no `!` channels or anonymous mode; the Go tests cover those with a
scripted fake server (`internal/irctest`).

## Layout

```
cmd/ircbot/          the bot daemon
cmd/ircbotctl/       control client
internal/irc/        IRC protocol: parsing, connection, flood control, reconnect
internal/bot/        channel handling, member tracking, event dispatch, Say()
internal/privacy/    outgoing text filter
internal/control/    control socket server
internal/chat/       chatbot: history, reply decisions, prompts, timing
internal/llm/        OpenAI-compatible client with backend failover
internal/config/     TOML configuration
internal/irctest/    fake IRC server for tests
```

## Chatbot

The chatbot (`internal/chat`) keeps the recent channel lines, without names,
and decides for each message whether to reply. Several things can trigger a
reply:

- **A wake word** (`chat.wake_words`, set in the config): very likely to get
  a reply. People use it openly, so the bot refuses to start if it overlaps
  the nick. A word matches at its start, so Finnish inflections match too
  ("kahvi" also matches "kahvia" and "kahville"). If a wake word arrives while
  a reply is being prepared, the bot answers it afterwards, within the same
  limits: `max_replies_per_hour`, `wake_word_chance` and `short_cooldown`.
- **A follow-up:** one of the first two messages shortly after the bot spoke
  (they are probably replies to it).
- **A question** (a message with a `?`): somewhat likely.
- **Any message:** a small random chance.

Cooldowns and `max_replies_per_hour` keep the bot from talking too much. With
`judge = true`, the model is also asked whether it wants to say anything, and
it can decline to reply at any time. Replies wait a human-like "reading"
and "typing" time before being sent.

The model is asked through any OpenAI-compatible API (Ollama, LM Studio).
Backends are tried in order, and one that fails is skipped for a while.
Thinking is off by default (`llm.reasoning = false`): replies come faster,
and short chat lines gain little from it. Turn it on to experiment; each
backend's `reasoning_effort` then sets how hard the model thinks, and
`llm.reasoning_max_tokens` leaves room for the thinking. Reasoning
(`<think>` blocks, separate reasoning fields) never reaches the channel. Model output is cleaned into one plain line, emoji are
removed (text emoticons like `:)` stay), and the result passes the
privacy filter like everything else.

The built-in persona is a casual Finnish IRC regular. To shape it:

- `chat.instructions` adds lines after the persona, built-in or custom.
  Use it to tone down a trait without rewriting everything, e.g.
  `"Älä kysele jatkuvasti. Kommentoi vain, jos sinulla on oikeasti
  sanottavaa."`
- `chat.persona` (inline) or `chat.persona_file` replaces the persona.

The anonymity and formatting rules are always added after both. Neither may
contain the bot's nick. `ircbotctl prompt` shows the full system prompt the
model currently gets.

Tuning without reconnecting to IRC:

```sh
$EDITOR config.toml
ircbotctl reload          # or: kill -HUP <pid>; applies [chat], [llm] and the persona
ircbotctl prompt          # the system prompt after the reload
ircbotctl chat off        # stop replying, keep listening
ircbotctl status          # includes reply counts, model latency and last error
```

**Model loading:** servers unload idle models (Ollama after 5 minutes by
default, LM Studio after 60), and loading one again takes 30–50 s. Two
per-backend options help:

- `warm_up = true` loads the model when the bot starts, on reload and on
  `ircbotctl chat on`, instead of on the first reply. Only backends with
  this option are warmed up, and a failed warm-up never falls back to
  another backend. Leave it off on a server shared with other software.
- `ttl = "4h"` (LM Studio only) keeps this model loaded longer while idle,
  without changing LM Studio's global setting. For Ollama, the equivalent
  is `OLLAMA_KEEP_ALIVE` on the server, which affects every model.

## Ideas for later

- Quiet hours.
- A GUI connecting to the control socket, with live events streamed from the
  bot.
- Warming up the model when the bot joins the channel.

## License

[MIT](LICENSE)
