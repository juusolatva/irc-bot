# ircbot

An IRC bot framework in Go, built to become a selective chatbot on a single
channel using a local language model through an OpenAI-compatible API
(LM Studio, Ollama). It is designed for anonymous channels such as IRCnet's
`+a` channels: the bot never refers to anyone by nick and never reveals its
own nick or anything about its connection.

**Status:** phase 1 (IRC framework) is done. The chatbot is phase 2.

## Privacy design

The bot is meant to be an anonymous voice on the channel, so its persona must
not be linkable to its nick, host or the machine it runs on. This is enforced
in layers:

1. **Handlers never see identities.** Channel events (`bot.Event`) carry only
   the text and a timestamp, with no sender nick, user or host. The language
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

   Other members' nicks are dropped, redacted or allowed, depending on
   `member_nick_policy`. The filter also turns text into one safe line: it
   removes control, formatting and CTCP characters, and strips a leading `/`
   or `!`.
3. **The connection is quiet.**
   - The bot never answers CTCP requests (VERSION would reveal the software,
     TIME the timezone).
   - It ignores private messages: answering them could link the nick to the
     channel persona.
   - It never replies to notices.
   - It sets user mode `+i` and sends an empty QUIT message.
   - It uses a generic username and real name by default.
   - It stays on one channel only.

What the bot can't hide: the IP address or host name the server sees. IRCnet
doesn't mask hosts, so anyone who knows the nick can WHOIS it. Keep the nick
unguessable, and don't run `identd` on the host.

## Build and test

Requires Go 1.26+ (developed on 1.27). Linux is the supported platform.

```sh
make build        # bin/ircbot and bin/ircbotctl
make check        # gofmt, go vet, tests with the race detector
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
`contrib/ircbot.service`.

## Control

`ircbotctl` talks to the running bot through a Unix socket (default
`$XDG_RUNTIME_DIR/ircbot/control.sock`). Only your user can access it, and
no network port is opened.

```sh
ircbotctl status
ircbotctl say "moi kaikille"
ircbotctl listen-only off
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
internal/config/     TOML configuration
internal/irctest/    fake IRC server for tests
```

## Roadmap: phase 2 (chatbot)

- An OpenAI-compatible chat client (`/v1/chat/completions`) with configurable
  base URL and model, for LM Studio or Ollama.
- A rolling context of recent channel lines, with no sender names.
- Deciding when to reply:
  - a configurable wake word
  - a base probability, raised for questions
  - cooldowns and an hourly cap
  - an optional yes/no check by the model
- Mainly Finnish, occasionally English, following the channel.
- Human-like reply delay.
- Control socket additions: change settings at runtime, stream events to a
  GUI.
