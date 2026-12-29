package irc

import "strings"

const redacted = "<redacted>"

// logLine returns line as it may be written to the log: server passwords
// and channel keys are replaced. m is the parsed line.
func logLine(line string, m *Message) string {
	keep := publicParams(m)
	if keep >= len(m.Params) {
		return strings.TrimRight(line, "\r\n")
	}
	var parts []string
	if m.Prefix != "" {
		parts = append(parts, ":"+m.Prefix)
	}
	parts = append(parts, m.Command)
	parts = append(parts, m.Params[:keep]...)
	return strings.Join(append(parts, redacted), " ")
}

// publicParams returns how many of m's first parameters hold no secret.
func publicParams(m *Message) int {
	switch m.Command {
	case "PASS":
		return 0
	case "JOIN": // <channels> [<keys>]
		return 1
	case "MODE": // <target> <modes> [<arguments>]
		return modeParams(m, 1)
	case "324": // RPL_CHANNELMODEIS: <me> <channel> <modes> [<arguments>]
		return modeParams(m, 2)
	}
	return len(m.Params)
}

// modeParams hides everything after the first mode string that contains k
// (channel key). Mode strings are the parameter at index first and later
// ones starting with a sign. All arguments are hidden: which one belongs to
// which mode depends on the server.
func modeParams(m *Message, first int) int {
	for i := first; i < len(m.Params); i++ {
		p := m.Params[i]
		isModes := i == first || strings.HasPrefix(p, "+") || strings.HasPrefix(p, "-")
		if isModes && strings.Contains(p, "k") {
			return i + 1
		}
	}
	return len(m.Params)
}
