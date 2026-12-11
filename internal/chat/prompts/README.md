# Prompt texts

The text the model sees, compiled into the binary with `go:embed`
(`internal/chat/prompt.go`). Edit these instead of Go code; rebuild to apply.
Leading and trailing whitespace is trimmed.

| File | Used for |
|---|---|
| `persona.txt` | Default persona, when `chat.persona` / `chat.persona_file` is not set |
| `rules.txt` | Always added after the persona and `chat.instructions` |
| `wake_words.txt` | Added when wake words are configured; `{wake_words}` is replaced by the quoted words |
| `transcript_header.txt` | Explains the transcript format above the recent messages |
| `task_wake_word.txt` | Request when a message used a wake word |
| `task_follow_up.txt` | Request when someone may be answering the bot |
| `task_default.txt` | Request for any other reply |
| `judge.txt` | Asks whether the bot wants to speak at all |

Some text is tied to code, so change both together:

- `transcript_header.txt` names the `Joku:` and `Sinä:` labels written by
  `Transcript`; `CleanReply` strips them if the model copies them.
- `judge.txt` asks for KYLLÄ or EI; `JudgeSaysYes` looks for `kyllä` / `yes`.
- `rules.txt` ends with the "answer `-`" convention that `CleanReply` treats as
  nothing to say.

`rules.txt` carries privacy rules (anonymity, never claiming to be human). It
is deliberately not configurable at runtime; see AGENTS.md before weakening it.
