// Command ircbotctl controls a running ircbot through its control socket.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"ircbot/internal/bot"
	"ircbot/internal/chat"
	"ircbot/internal/config"
	"ircbot/internal/control"
)

const usage = `Usage: ircbotctl [-config FILE | -socket PATH] COMMAND

Commands:
  status                 show connection and channel state
  say TEXT...            say something on the channel (privacy filter applies)
  listen-only on|off     stop or start actually sending messages
  chat on|off            turn the chatbot's replies on or off
  reload                 re-read [chat], [llm] and the persona file from the config
  prompt                 show the system prompt the model currently gets
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run executes one command and returns the process exit code: 0 on success,
// 1 when the command fails and 2 for invalid usage.
func run(args []string, stdout, stderr io.Writer) int {
	stdout, stderr = safeWriter{stdout}, safeWriter{stderr}
	flags := flag.NewFlagSet("ircbotctl", flag.ContinueOnError)
	flags.SetOutput(stderr)
	configPath := flags.String("config", "", "read the socket path from this config file")
	socket := flags.String("socket", "", "control socket path (default: "+config.DefaultSocketPath()+")")
	flags.Usage = func() {
		fmt.Fprint(stderr, usage)
		flags.PrintDefaults()
	}
	// Parse reports its own errors and prints the usage.
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		return 0
	} else if err != nil {
		return 2
	}

	req, err := buildRequest(flags.Args())
	if err != nil {
		fmt.Fprintln(stderr, "ircbotctl:", err)
		flags.Usage()
		return 2
	}
	if err := execute(*configPath, *socket, req, stdout); err != nil {
		fmt.Fprintln(stderr, "ircbotctl:", err)
		return 1
	}
	return 0
}

// execute sends req to the bot and prints the result.
func execute(configPath, socket string, req control.Request, stdout io.Writer) error {
	path, err := socketPath(configPath, socket)
	if err != nil {
		return err
	}
	resp, err := control.Call(path, req)
	if err != nil {
		return fmt.Errorf("cannot reach the bot at %s: %w", path, err)
	}
	if !resp.OK {
		return errors.New(resp.Error)
	}
	return printResult(stdout, req.Cmd, resp.Result)
}

func socketPath(configPath, socket string) (string, error) {
	if socket != "" {
		return socket, nil
	}
	if configPath != "" {
		cfg, _, err := config.Load(configPath)
		if err != nil {
			return "", err
		}
		return cfg.Control.Socket, nil
	}
	return config.DefaultSocketPath(), nil
}

func buildRequest(args []string) (control.Request, error) {
	if len(args) == 0 {
		return control.Request{}, fmt.Errorf("no command given")
	}
	switch args[0] {
	case "status":
		return control.Request{Cmd: "status"}, nil
	case "say":
		text := strings.Join(args[1:], " ")
		if strings.TrimSpace(text) == "" {
			return control.Request{}, fmt.Errorf("say needs text")
		}
		return control.Request{Cmd: "say", Text: text}, nil
	case "listen-only":
		if len(args) != 2 || (args[1] != "on" && args[1] != "off") {
			return control.Request{}, fmt.Errorf("listen-only needs on or off")
		}
		on := args[1] == "on"
		return control.Request{Cmd: "listen_only", Value: &on}, nil
	case "chat":
		if len(args) != 2 || (args[1] != "on" && args[1] != "off") {
			return control.Request{}, fmt.Errorf("chat needs on or off")
		}
		on := args[1] == "on"
		return control.Request{Cmd: "chat", Value: &on}, nil
	case "reload":
		return control.Request{Cmd: "reload"}, nil
	case "prompt":
		return control.Request{Cmd: "prompt"}, nil
	}
	return control.Request{}, fmt.Errorf("unknown command %q", args[0])
}

func printResult(w io.Writer, cmd string, raw json.RawMessage) error {
	switch cmd {
	case "status":
		var st control.Status
		if err := json.Unmarshal(raw, &st); err != nil {
			return err
		}
		printStatus(w, st.Bot)
		if st.Chat != nil {
			printChatStatus(w, *st.Chat)
		}
	case "say":
		var r struct{ Sent string }
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}
		fmt.Fprintln(w, "sent:", r.Sent)
	case "listen_only":
		var r struct {
			ListenOnly bool `json:"listen_only"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}
		fmt.Fprintln(w, "listen-only:", onOff(r.ListenOnly))
	case "chat":
		var r struct {
			Chat bool `json:"chat"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}
		fmt.Fprintln(w, "chat:", onOff(r.Chat))
	case "reload":
		fmt.Fprintln(w, "reloaded (see the bot's log for details)")
	case "prompt":
		var r struct{ Prompt string }
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}
		fmt.Fprintln(w, r.Prompt)
	}
	return nil
}

// rowPrinter returns a function that prints one "key: value" line. Line
// breaks in the value are replaced, so it can't imitate other rows.
func rowPrinter(w io.Writer) func(k string, v any) {
	return func(k string, v any) {
		value := strings.Join(strings.FieldsFunc(fmt.Sprint(v), isLineBreak), "; ")
		fmt.Fprintf(w, "%-18s %s\n", k+":", value)
	}
}

func isLineBreak(r rune) bool { return r == '\n' || r == '\r' }

func printStatus(w io.Writer, st bot.Status) {
	row := rowPrinter(w)
	row("connected", yesNo(st.Connected))
	if st.Connected {
		row("server", st.Server)
		row("nick", st.Nick)
	}
	row("channel", st.Channel)
	row("joined", yesNo(st.Joined))
	row("anonymous channel", yesNo(st.Anonymous))
	row("known members", st.Members)
	row("listen-only", onOff(st.ListenOnly))
	row("messages sent", st.Sent)
	row("filtered replies", st.Filtered)
	if st.DroppedEvents > 0 {
		row("dropped events", st.DroppedEvents)
	}
	row("uptime", time.Since(st.Started).Round(time.Second))
	if !st.LastActivity.IsZero() {
		row("last activity", time.Since(st.LastActivity).Round(time.Second).String()+" ago")
	}
}

func printChatStatus(w io.Writer, st chat.Status) {
	row := rowPrinter(w)
	fmt.Fprintln(w)
	row("chat", onOff(st.Enabled))
	row("model", st.Model)
	if len(st.WakeWords) > 0 {
		row("wake words", strings.Join(st.WakeWords, ", "))
	}
	row("replies/hour", fmt.Sprintf("%d of max %d", st.RepliesLastHour, st.MaxPerHour))
	if !st.LastReply.IsZero() {
		row("last reply", time.Since(st.LastReply).Round(time.Second).String()+" ago")
	}
	if st.LastBackend != "" {
		row("last backend", st.LastBackend+" ("+st.LastLatency+")")
	}
	row("generated", st.Generated)
	row("model declined", st.Declined)
	row("filtered", st.Filtered)
	row("history lines", st.HistoryLines)
	if st.Busy {
		row("busy", "preparing a reply")
	}
	if st.LastError != "" {
		row("last error", time.Since(st.LastErrorAt).Round(time.Second).String()+" ago: "+st.LastError)
	}
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}
