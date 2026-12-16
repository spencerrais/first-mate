package hc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Runner abstracts external command execution for testing.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) (stdout []byte, stderr []byte, err error)
}

// ExecRunner executes real system binaries via os/exec.
type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

// Client wraps the `hc` (herdr-core) CLI.
type Client struct {
	Runner        Runner
	Bin           string
	RetryAttempts int
	RetryDelay    time.Duration
	Sleep         func(ctx context.Context, d time.Duration) error
}

// NewClient constructs a Client backed by ExecRunner.
func NewClient() *Client {
	return &Client{
		Runner:        ExecRunner{},
		Bin:           "hc",
		RetryAttempts: 6,
		RetryDelay:    500 * time.Millisecond,
	}
}

func (c *Client) bin() string {
	if c.Bin != "" {
		return c.Bin
	}
	return "hc"
}

// Binary returns the configured hc executable name/path.
func (c *Client) Binary() string {
	return c.bin()
}

// UsesExec reports whether the client executes real OS binaries.
func (c *Client) UsesExec() bool {
	if c.Runner == nil {
		return true
	}
	switch c.Runner.(type) {
	case ExecRunner, *ExecRunner:
		return true
	default:
		return false
	}
}

func (c *Client) runner() Runner {
	if c.Runner != nil {
		return c.Runner
	}
	return ExecRunner{}
}

func (c *Client) sleep(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// TerminalStatus unmarshals either a plain string ("working") from `hc ls --json`
// or a structured OSC 7501 status object from `hc get --json` / `hc run --json`.
type TerminalStatus struct {
	State string `json:"state"`
	App   string `json:"app,omitempty"`
	Kind  string `json:"kind,omitempty"`
	Msg   string `json:"msg,omitempty"`
	Title string `json:"title,omitempty"`
}

func (s *TerminalStatus) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if trimmed[0] == '"' {
		var state string
		if err := json.Unmarshal(trimmed, &state); err != nil {
			return err
		}
		s.State = state
		return nil
	}
	type alias TerminalStatus
	var obj alias
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return err
	}
	*s = TerminalStatus(obj)
	return nil
}

// StateString returns the status state word or empty string when nil.
func (s *TerminalStatus) StateString() string {
	if s == nil {
		return ""
	}
	return s.State
}

// FirstMessage reflects hc's template first_message result.
type FirstMessage struct {
	Sent    bool    `json:"sent"`
	Reason  *string `json:"reason,omitempty"`
	Started *bool   `json:"started,omitempty"`
	Turn    *uint64 `json:"turn,omitempty"`
}

// Terminal models a terminal returned by `hc ls`, `hc get`, or `hc run`.
type Terminal struct {
	Address      string            `json:"address"`
	Name         string            `json:"name,omitempty"`
	Cwd          string            `json:"cwd,omitempty"`
	State        string            `json:"state,omitempty"`
	Agent        string            `json:"agent,omitempty"`
	Status       *TerminalStatus   `json:"status,omitempty"`
	Parent       string            `json:"parent,omitempty"`
	Where        string            `json:"where,omitempty"`
	Template     string            `json:"template,omitempty"`
	Turn         uint64            `json:"turn,omitempty"`
	Labels       map[string]string `json:"labels,omitempty"`
	FirstMessage *FirstMessage     `json:"first_message,omitempty"`
}

// SendResult models `hc send --json` output.
type SendResult struct {
	Started *bool   `json:"started,omitempty"`
	Status  *string `json:"status,omitempty"`
	Turn    uint64  `json:"turn"`
}

// RunOptions configures `hc run`.
type RunOptions struct {
	BG       bool
	NoParent bool
	Parent   string
	Keep     bool
	Cwd      string
	Name     string
	Labels   []string
	Template string
	Task     string
	Argv     []string
}

// SanitizeName converts an arbitrary string into a valid hc terminal name
// (1-32 chars of [a-z0-9-_]).
func SanitizeName(raw string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	prevDash := false
	for _, r := range lower {
		isValid := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_'
		if isValid {
			if r == '-' {
				if prevDash {
					continue
				}
				prevDash = true
			} else {
				prevDash = false
			}
			b.WriteRune(r)
		} else {
			if !prevDash && b.Len() > 0 {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	res := strings.Trim(b.String(), "-_")
	if len(res) > 32 {
		res = strings.TrimRight(res[:32], "-_")
	}
	if res == "" {
		return "fm"
	}
	return res
}

// Run launches a terminal via `hc run`.
func (c *Client) Run(ctx context.Context, opts RunOptions) (*Terminal, error) {
	args := []string{"run"}
	if opts.BG {
		args = append(args, "--bg")
	}
	args = append(args, "--json")
	if opts.NoParent {
		args = append(args, "--no-parent")
	} else if opts.Parent != "" {
		args = append(args, "--parent", opts.Parent)
	}
	if opts.Keep {
		args = append(args, "--keep")
	}
	if opts.Cwd != "" {
		args = append(args, "--cwd", opts.Cwd)
	}
	if opts.Name != "" {
		args = append(args, "--name", opts.Name)
	}
	for _, lbl := range opts.Labels {
		if lbl != "" {
			args = append(args, "--label", lbl)
		}
	}
	if opts.Template != "" {
		args = append(args, opts.Template)
		if opts.Task != "" {
			args = append(args, opts.Task)
		}
	} else if len(opts.Argv) > 0 {
		args = append(args, "--")
		args = append(args, opts.Argv...)
	}

	stdout, stderr, err := c.runner().Run(ctx, c.bin(), args...)
	if err != nil {
		return nil, fmt.Errorf("hc run failed: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	var term Terminal
	if err := json.Unmarshal(stdout, &term); err != nil {
		return nil, fmt.Errorf("parse hc run output: %w (raw: %s)", err, strings.TrimSpace(string(stdout)))
	}
	return &term, nil
}

type listEnvelope struct {
	Terminals []Terminal `json:"terminals"`
}

// List invokes `hc ls --json` with optional `--all` and `--label` filters.
func (c *Client) List(ctx context.Context, all bool, labels ...string) ([]Terminal, error) {
	args := []string{"ls", "--json"}
	if all {
		args = append(args, "--all")
	}
	for _, lbl := range labels {
		if lbl != "" {
			args = append(args, "--label", lbl)
		}
	}
	stdout, stderr, err := c.runner().Run(ctx, c.bin(), args...)
	if err != nil {
		return nil, fmt.Errorf("hc ls failed: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	trimmed := bytes.TrimSpace(stdout)
	if len(trimmed) == 0 {
		return []Terminal{}, nil
	}
	if trimmed[0] == '[' {
		var list []Terminal
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, fmt.Errorf("parse hc ls array: %w", err)
		}
		return list, nil
	}
	var env listEnvelope
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return nil, fmt.Errorf("parse hc ls output: %w", err)
	}
	if env.Terminals == nil {
		return []Terminal{}, nil
	}
	return env.Terminals, nil
}

// Get fetches full details (including labels) for one terminal via `hc get <id> --json`.
func (c *Client) Get(ctx context.Context, addr string) (*Terminal, error) {
	stdout, stderr, err := c.runner().Run(ctx, c.bin(), "get", addr, "--json")
	if err != nil {
		return nil, fmt.Errorf("hc get %s failed: %w (%s)", addr, err, strings.TrimSpace(string(stderr)))
	}
	var term Terminal
	if err := json.Unmarshal(stdout, &term); err != nil {
		return nil, fmt.Errorf("parse hc get %s output: %w", addr, err)
	}
	return &term, nil
}

// ListWithLabels calls `hc ls --json` and hydrates any terminal lacking labels via `hc get <id> --json`.
func (c *Client) ListWithLabels(ctx context.Context, all bool, labels ...string) ([]Terminal, error) {
	terms, err := c.List(ctx, all, labels...)
	if err != nil {
		return nil, err
	}
	out := make([]Terminal, 0, len(terms))
	for _, t := range terms {
		if len(t.Labels) == 0 && t.Address != "" {
			if full, err := c.Get(ctx, t.Address); err == nil && full != nil {
				if full.Where == "" {
					full.Where = t.Where
				}
				if full.Agent == "" {
					full.Agent = t.Agent
				}
				if full.Status == nil {
					full.Status = t.Status
				}
				t = *full
			}
		}
		out = append(out, t)
	}
	return out, nil
}

// Send submits text to a terminal via `hc send --json`. Never passes --force.
func (c *Client) Send(ctx context.Context, addr, text, ifStatus string) (*SendResult, error) {
	args := []string{"send", "--json"}
	if ifStatus != "" {
		args = append(args, "--if", ifStatus)
	}
	args = append(args, addr, text)
	stdout, stderr, err := c.runner().Run(ctx, c.bin(), args...)
	if err != nil {
		return nil, fmt.Errorf("hc send %s failed: %w (%s)", addr, err, strings.TrimSpace(string(stderr)))
	}
	var res SendResult
	if len(bytes.TrimSpace(stdout)) > 0 {
		_ = json.Unmarshal(stdout, &res)
	}
	return &res, nil
}

// Kill terminates a live terminal via `hc kill --json <addr>`.
func (c *Client) Kill(ctx context.Context, addr string) error {
	_, stderr, err := c.runner().Run(ctx, c.bin(), "kill", "--json", addr)
	if err != nil {
		return fmt.Errorf("hc kill %s failed: %w (%s)", addr, err, strings.TrimSpace(string(stderr)))
	}
	return nil
}

// Remove deletes a finished terminal record via `hc rm --json <addr>`.
func (c *Client) Remove(ctx context.Context, addr string) error {
	_, stderr, err := c.runner().Run(ctx, c.bin(), "rm", "--json", addr)
	if err != nil {
		return fmt.Errorf("hc rm %s failed: %w (%s)", addr, err, strings.TrimSpace(string(stderr)))
	}
	return nil
}

// EnsureFirstMessageSent retries sending the initial task for template-launched
// terminals when `hc run`'s first_message was not yet delivered. It refuses to
// send if the terminal is blocked (e.g. awaiting user permission/approval).
func (c *Client) EnsureFirstMessageSent(ctx context.Context, term *Terminal, task string) *FirstMessage {
	if strings.TrimSpace(task) == "" {
		return &FirstMessage{Sent: true}
	}
	if term != nil && term.FirstMessage != nil && term.FirstMessage.Sent {
		return term.FirstMessage
	}
	if term == nil || term.Address == "" {
		reason := "missing terminal address"
		return &FirstMessage{Sent: false, Reason: &reason}
	}

	attempts := c.RetryAttempts
	if attempts <= 0 {
		attempts = 6
	}
	delay := c.RetryDelay
	if delay <= 0 {
		delay = 500 * time.Millisecond
	}

	lastReason := "first message not sent"
	if term.FirstMessage != nil && term.FirstMessage.Reason != nil && *term.FirstMessage.Reason != "" {
		lastReason = *term.FirstMessage.Reason
	}

	for i := 0; i < attempts; i++ {
		if i > 0 {
			if err := c.sleep(ctx, delay); err != nil {
				reason := err.Error()
				return &FirstMessage{Sent: false, Reason: &reason}
			}
		}

		cur, err := c.Get(ctx, term.Address)
		if err == nil && cur != nil {
			if cur.State != "" && cur.State != "live" {
				reason := "terminal is not live (" + cur.State + ")"
				return &FirstMessage{Sent: false, Reason: &reason}
			}
			st := cur.Status.StateString()
			if st == "blocked" {
				reason := "terminal is blocked"
				if cur.Status != nil && cur.Status.Msg != "" {
					reason = "terminal is blocked: " + cur.Status.Msg
				}
				return &FirstMessage{Sent: false, Reason: &reason}
			}
			if st == "working" {
				started := true
				return &FirstMessage{Sent: true, Started: &started}
			}
		}

		res, sendErr := c.Send(ctx, term.Address, task, "")
		if sendErr == nil {
			fm := &FirstMessage{Sent: true}
			if res != nil {
				fm.Started = res.Started
				turn := res.Turn
				fm.Turn = &turn
			}
			return fm
		}
		lastReason = sendErr.Error()
	}

	return &FirstMessage{Sent: false, Reason: &lastReason}
}
