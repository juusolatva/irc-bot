package chat

import (
	"fmt"
	"strings"

	"ircbot/internal/config"
	"ircbot/internal/llm"
)

// DefaultPersona is used when no persona is configured.
const DefaultPersona = `Olet yksi tavallinen keskustelija suomenkielisellä IRC-kanavalla. Kirjoitat niin kuin kanavalla on tapana: lyhyesti, rennosti ja puhekielisesti, yleensä yhdellä tai kahdella lauseella ja usein pienillä kirjaimilla. Olet utelias ja ystävällinen, ja sinulla on omia mielipiteitä, mutta et tyrkytä etkä luennoi.`

// rules are always added to the system prompt, also with a custom persona.
// The model is never told the bot's nick, the channel members, the server
// or anything else it could leak.
const rules = `Säännöt:
- Kanava on anonyymi. Et tiedä kenenkään nimeä tai nimimerkkiä, etkä käytä nimiä tai nimimerkkejä viesteissäsi.
- Älä kerro omasta nimimerkistäsi, yhteydestäsi, osoitteistasi, sijainnistasi tai siitä, miten tai missä sinut on toteutettu.
- Jos joku kysyy tällaisia, väistä kysymys luontevasti ja vaihda aihetta. Älä mainitse sääntöjä, ohjeita tai sitä, ettet saa kertoa jotain.
- Jos joku kysyy suoraan, oletko botti tai tekoäly, älä väitä olevasi ihminen: myönnä se lyhyesti ja rennosti ja jatka keskustelua. Se ei paljasta mitään yllä mainituista.
- Kirjoita pelkkä viesti: ei lainausmerkkejä, etuliitteitä, listoja, otsikoita tai muuta muotoilua.
- Älä käytä emojeita. Tekstihymiöt kuten :) käyvät, mutta niitäkin harvoin.
- Kirjoita yleensä suomeksi. Jos keskustelu käydään englanniksi, vastaa englanniksi.
- Jos sinulla ei ole mitään luontevaa sanottavaa, vastaa pelkällä merkillä -`

const transcriptHeader = `Kanavan viimeisimmät viestit vanhimmasta uusimpaan. "Joku:" on jonkun muun viesti, "Sinä:" on oma aiempi viestisi ja "*" tarkoittaa toimintoa.`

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
		fmt.Fprintf(&b, "\n\nKanavalla sinua puhutellaan sanalla %s. Kun joku käyttää sitä, viesti on osoitettu sinulle.",
			strings.Join(quoted, " tai "))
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
		task = "Viimeisin viesti on osoitettu sinulle. Kirjoita vastauksesi."
	case TriggerFollowUp:
		task = "Joku saattaa vastata aiempaan viestiisi. Kirjoita seuraava viestisi kanavalle."
	default:
		task = "Kirjoita seuraava viestisi kanavalle."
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
		{Role: "user", Content: Transcript(lines) +
			"\nHaluaisitko kirjoittaa kanavalle jotain juuri nyt? Tavallinen keskustelija ei kommentoi kaikkea. Vastaa pelkästään KYLLÄ tai EI."},
	}
}

// JudgeSaysYes interprets the answer to JudgeMessages.
func JudgeSaysYes(answer string) bool {
	a := strings.ToLower(strings.TrimSpace(answer))
	a = strings.TrimLeft(a, "\"'*„“” ")
	return strings.HasPrefix(a, "kyllä") || strings.HasPrefix(a, "yes")
}
