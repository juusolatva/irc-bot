package chat

import (
	"embed"
	"fmt"
	"strings"

	"ircbot/internal/config"
	"ircbot/internal/llm"
)

// The prompt texts live in prompts/*.txt (see prompts/README.md) and are
// compiled into the binary. The model is never told the bot's nick, the
// channel members, the server or anything else it could leak.
//
//go:embed prompts/*.txt
var promptFiles embed.FS

// wakeWordsPlaceholder in prompts/wake_words.txt is replaced by the
// quoted wake words.
const wakeWordsPlaceholder = "{wake_words}"

var (
	// DefaultPersona is used when no persona is configured.
	DefaultPersona = promptText("persona.txt")
	// rules are always added to the system prompt, also with a custom persona.
	rules            = promptText("rules.txt")
	wakeWordsLine    = promptText("wake_words.txt")
	transcriptHeader = promptText("transcript_header.txt")
	taskWakeWord     = promptText("task_wake_word.txt")
	taskFollowUp     = promptText("task_follow_up.txt")
	taskDefault      = promptText("task_default.txt")
	judgeQuestion    = promptText("judge.txt")
)

// promptText reads an embedded prompt file. The files are compiled in, so
// a missing or empty one is a build mistake, not a runtime condition.
func promptText(name string) string {
	data, err := promptFiles.ReadFile("prompts/" + name)
	if err != nil {
		panic("chat: " + err.Error())
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		panic("chat: prompts/" + name + " is empty")
	}
	return text
}

// Prompt is the configurable part of the system prompt.
type Prompt struct {
	Persona      string // "" = DefaultPersona
	Instructions string // added after the persona
	WakeWords    []string
}

// PromptFrom takes the prompt settings from the [chat] configuration.
func PromptFrom(c config.Chat) Prompt {
	return Prompt{Persona: c.Persona, Instructions: c.Instructions, WakeWords: c.WakeWords}
}

// SystemPrompt builds the system message: the persona, the extra
// instructions, the rules and the wake words. The rules come after the
// user's text so they have the last word.
func SystemPrompt(p Prompt) string {
	persona := strings.TrimSpace(p.Persona)
	if persona == "" {
		persona = DefaultPersona
	}
	var b strings.Builder
	b.WriteString(persona)
	if inst := strings.TrimSpace(p.Instructions); inst != "" {
		b.WriteString("\n\n")
		b.WriteString(inst)
	}
	b.WriteString("\n\n")
	b.WriteString(rules)
	if len(p.WakeWords) > 0 {
		quoted := make([]string, len(p.WakeWords))
		for i, w := range p.WakeWords {
			quoted[i] = fmt.Sprintf("%q", w)
		}
		b.WriteString("\n\n")
		b.WriteString(strings.ReplaceAll(wakeWordsLine, wakeWordsPlaceholder, strings.Join(quoted, " tai ")))
	}
	return b.String()
}

// Transcript formats history lines for the prompt, without any names.
func Transcript(lines []Line) string {
	var b strings.Builder
	b.WriteString(transcriptHeader)
	b.WriteString("\n\n")
	for _, l := range lines {
		if l.Own {
			b.WriteString("Sinä: ")
		} else {
			b.WriteString("Joku: ")
		}
		if l.Action {
			b.WriteString("* ")
		}
		b.WriteString(l.Text)
		b.WriteByte('\n')
	}
	return b.String()
}

// ReplyMessages builds the request for writing the bot's next message.
func ReplyMessages(p Prompt, lines []Line, t Trigger) []llm.Message {
	var task string
	switch t {
	case TriggerWakeWord:
		task = taskWakeWord
	case TriggerFollowUp:
		task = taskFollowUp
	default:
		task = taskDefault
	}
	return []llm.Message{
		{Role: "system", Content: SystemPrompt(p)},
		{Role: "user", Content: Transcript(lines) + "\n" + task},
	}
}

// JudgeMessages builds the request asking whether the bot should speak.
func JudgeMessages(p Prompt, lines []Line) []llm.Message {
	return []llm.Message{
		{Role: "system", Content: SystemPrompt(p)},
		{Role: "user", Content: Transcript(lines) + "\n" + judgeQuestion},
	}
}

// JudgeSaysYes interprets the answer to JudgeMessages.
func JudgeSaysYes(answer string) bool {
	a := strings.ToLower(strings.TrimSpace(answer))
	a = strings.TrimLeft(a, "\"'*„“” ")
	return strings.HasPrefix(a, "kyllä") || strings.HasPrefix(a, "yes")
}
