package chat

import (
	"fmt"
	"strings"

	"ircbot/internal/llm"
)

// DefaultPersona is used when no persona file is configured.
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
- Kirjoita yleensä suomeksi. Jos keskustelu käydään englanniksi, vastaa englanniksi.
- Jos sinulla ei ole mitään luontevaa sanottavaa, vastaa pelkällä merkillä -`

const transcriptHeader = `Kanavan viimeisimmät viestit vanhimmasta uusimpaan. "Joku:" on jonkun muun viesti, "Sinä:" on oma aiempi viestisi ja "*" tarkoittaa toimintoa.`

// SystemPrompt builds the system message from the persona and the rules.
func SystemPrompt(persona string, wakeWords []string) string {
	if strings.TrimSpace(persona) == "" {
		persona = DefaultPersona
	}
	var b strings.Builder
	b.WriteString(strings.TrimSpace(persona))
	b.WriteString("\n\n")
	b.WriteString(rules)
	if len(wakeWords) > 0 {
		quoted := make([]string, len(wakeWords))
		for i, w := range wakeWords {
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
func ReplyMessages(persona string, wakeWords []string, lines []Line, t Trigger) []llm.Message {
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
		{Role: "system", Content: SystemPrompt(persona, wakeWords)},
		{Role: "user", Content: Transcript(lines) + "\n" + task},
	}
}

// JudgeMessages builds the request asking whether the bot should speak.
func JudgeMessages(persona string, wakeWords []string, lines []Line) []llm.Message {
	return []llm.Message{
		{Role: "system", Content: SystemPrompt(persona, wakeWords)},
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
