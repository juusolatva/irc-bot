// Package control implements the bot's local control interface: a Unix
// domain socket speaking newline-delimited JSON. Only the user running the bot
// can connect (the socket and its directory are private, and on Linux the
// peer's UID is checked). No network port is opened.
//
// Protocol: each request is one JSON object on one line, and each gets one
// JSON response line.
//
//	{"cmd":"status"}
//	{"cmd":"say","text":"moi"}
//	{"cmd":"listen_only","value":false}
//	{"cmd":"chat","value":true}
//	{"cmd":"reload"}
//	{"cmd":"prompt"}
//
// Responses are {"ok":true,"result":...} or {"ok":false,"error":"..."}.
package control

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"ircbot/internal/bot"
	"ircbot/internal/chat"
)

// Controller is what the control interface can do with the running bot.
type Controller interface {
	Status() Status
	Say(text string) (string, error)
	SetListenOnly(on bool)
	// SetChatEnabled turns the chatbot's replies on or off. ctx limits
	// background work the change starts, such as a model warm-up. The
	// server passes the context given to Serve, so that work ends on
	// shutdown, not when the request is done.
	SetChatEnabled(ctx context.Context, on bool) error
	// Reload re-reads the configuration file and applies the settings that
	// can change without reconnecting. ctx is used as for SetChatEnabled.
	Reload(ctx context.Context) error
	// SystemPrompt returns the system prompt the chatbot currently sends to
	// the model.
	SystemPrompt() string
}

// Status is the combined state returned by the status command.
type Status struct {
	Bot  bot.Status   `json:"bot"`
	Chat *chat.Status `json:"chat,omitempty"`
}

// Request is one control command.
type Request struct {
	Cmd   string `json:"cmd"`
	Text  string `json:"text,omitempty"`
	Value *bool  `json:"value,omitempty"`
}

// Response answers one Request.
type Response struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

const (
	maxRequestBytes = 64 * 1024
	idleTimeout     = 10 * time.Minute
)

// Server serves the control socket.
type Server struct {
	path string
	ctl  Controller
	log  *slog.Logger
}

// NewServer creates a control server for the socket at path.
func NewServer(path string, ctl Controller, log *slog.Logger) *Server {
	return &Server{path: path, ctl: ctl, log: log}
}

// Listen creates the socket. It fails if another instance is already
// listening on it, or if other users could tamper with its directory. Call Serve to accept connections.
func (s *Server) Listen() (net.Listener, error) {
	if err := prepareDir(filepath.Dir(s.path)); err != nil {
		return nil, err
	}
	if err := removeStale(s.path); err != nil {
		return nil, err
	}
	ln, err := net.Listen("unix", s.path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(s.path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// prepareDir creates the socket's directory if needed and checks that it is
// safe to use.
func prepareDir(dir string) error {
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	return checkDir(dir)
}

// removeStale removes a socket nobody is listening on. It fails if someone
// is, or if path is something other than a socket.
func removeStale(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil // nothing there; otherwise listening will fail
	}
	if fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("%s exists and is not a socket", path)
	}
	if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
		c.Close()
		return fmt.Errorf("another instance is already listening on %s", path)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("removing stale socket: %w", err)
	}
	return nil
}

// Serve accepts connections until ctx is cancelled, then removes the socket.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	defer os.Remove(s.path)

	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if err := checkPeer(conn); err != nil {
			s.log.Warn("rejected control connection", "err", err)
			conn.Close()
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.serveConn(ctx, conn)
		}()
	}
}

func (s *Server) serveConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 4096), maxRequestBytes)
	enc := json.NewEncoder(conn)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(idleTimeout))
		if !sc.Scan() {
			return
		}
		var req Request
		var resp Response
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			resp = Response{Error: "invalid JSON request"}
		} else {
			resp = s.handle(ctx, req)
		}
		if err := enc.Encode(resp); err != nil {
			return
		}
	}
}

func (s *Server) handle(ctx context.Context, req Request) Response {
	switch req.Cmd {
	case "status":
		return result(s.ctl.Status())
	case "say":
		return s.say(req.Text)
	case "listen_only":
		if req.Value == nil {
			return Response{Error: "listen_only needs a boolean value"}
		}
		s.ctl.SetListenOnly(*req.Value)
		return result(map[string]bool{"listen_only": *req.Value})
	case "chat":
		if req.Value == nil {
			return Response{Error: "chat needs a boolean value"}
		}
		if err := s.ctl.SetChatEnabled(ctx, *req.Value); err != nil {
			return Response{Error: err.Error()}
		}
		return result(map[string]bool{"chat": *req.Value})
	case "reload":
		s.log.Info("reload requested via control socket")
		if err := s.ctl.Reload(ctx); err != nil {
			return Response{Error: err.Error()}
		}
		return result(map[string]bool{"reloaded": true})
	case "prompt":
		return result(map[string]string{"prompt": s.ctl.SystemPrompt()})
	case "":
		return Response{Error: "missing cmd"}
	default:
		return Response{Error: "unknown command " + req.Cmd}
	}
}

// say handles the say command. The text goes through the bot's Say, which
// applies the privacy filter.
func (s *Server) say(text string) Response {
	if text == "" {
		return Response{Error: "say needs text"}
	}
	s.log.Info("say requested via control socket")
	sent, err := s.ctl.Say(text)
	if errors.Is(err, bot.ErrListenOnly) {
		return Response{Error: "listen-only mode is on; nothing was sent (would have said: " + sent + ")"}
	}
	if err != nil {
		return Response{Error: err.Error()}
	}
	return result(map[string]string{"sent": sent})
}

func result(v any) Response {
	data, err := json.Marshal(v)
	if err != nil {
		return Response{Error: err.Error()}
	}
	return Response{OK: true, Result: data}
}

// Call sends one request to the control socket at path and returns the
// response. Used by ircbotctl.
func Call(path string, req Request) (*Response, error) {
	conn, err := net.DialTimeout("unix", path, 5*time.Second)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	// Another user may have put a socket of their own at path.
	if err := checkPeer(conn); err != nil {
		return nil, fmt.Errorf("not talking to the bot: %w", err)
	}
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return nil, err
	}
	var resp Response
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return nil, err
	}
	return &resp, nil
}
