package herdr

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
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

// Client wraps `herdr-app` CLI operations.
type Client struct {
	Runner       Runner
	Bin          string
	PollAttempts int
	PollInterval time.Duration
	Sleep        func(ctx context.Context, d time.Duration) error
}

// NewClient constructs a Client backed by ExecRunner.
func NewClient() *Client {
	return &Client{
		Runner:       ExecRunner{},
		Bin:          "herdr-app",
		PollAttempts: 25,
		PollInterval: 150 * time.Millisecond,
	}
}

func (c *Client) bin() string {
	if c.Bin != "" {
		return c.Bin
	}
	return "herdr-app"
}

// Binary returns the configured herdr-app executable name/path.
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

func (c *Client) pollAttempts() int {
	if c.PollAttempts > 0 {
		return c.PollAttempts
	}
	return 25
}

func (c *Client) pollInterval() time.Duration {
	if c.PollInterval > 0 {
		return c.PollInterval
	}
	return 150 * time.Millisecond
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

// ListResponse models `herdr-app ls` JSON output.
type ListResponse struct {
	Spaces []Space `json:"spaces"`
}

// Space models a Herdr Desktop space.
type Space struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	Folder  string  `json:"folder"`
	Machine *string `json:"machine"`
	Active  bool    `json:"active"`
	Tabs    []Tab   `json:"tabs"`
}

// Tab models a tab inside a Herdr space.
type Tab struct {
	ID        string        `json:"id"`
	Name      string        `json:"name"`
	Active    bool          `json:"active"`
	Settled   bool          `json:"settled"`
	Terminals []TabTerminal `json:"terminals"`
}

// TabTerminal models a terminal attached to a pane inside a tab.
type TabTerminal struct {
	Terminal string  `json:"terminal"`
	Pane     string  `json:"pane"`
	Status   *string `json:"status"`
	App      *string `json:"app"`
	Name     *string `json:"name"`
}

func realPath(p string) string {
	if p == "" {
		return ""
	}
	abs, err := filepath.Abs(p)
	if err == nil {
		p = abs
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(p)
}

func isLocalSpace(s Space) bool {
	return s.Machine == nil || strings.TrimSpace(*s.Machine) == ""
}

// ListSpaces invokes `herdr-app ls` and returns all open spaces.
func (c *Client) ListSpaces(ctx context.Context) ([]Space, error) {
	stdout, stderr, err := c.runner().Run(ctx, c.bin(), "ls")
	if err != nil {
		return nil, fmt.Errorf("herdr-app ls failed: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	var resp ListResponse
	if err := json.Unmarshal(stdout, &resp); err != nil {
		return nil, fmt.Errorf("parse herdr-app ls output: %w", err)
	}
	if resp.Spaces == nil {
		return []Space{}, nil
	}
	return resp.Spaces, nil
}

// FindSpaceByFolder searches local Herdr spaces by realpath folder equality.
func (c *Client) FindSpaceByFolder(ctx context.Context, folder string) (*Space, error) {
	spaces, err := c.ListSpaces(ctx)
	if err != nil {
		return nil, err
	}
	return matchSpaceByFolder(spaces, folder), nil
}

func matchSpaceByFolder(spaces []Space, folder string) *Space {
	target := realPath(folder)
	for i := range spaces {
		if !isLocalSpace(spaces[i]) {
			continue
		}
		if realPath(spaces[i].Folder) == target {
			s := spaces[i]
			return &s
		}
	}
	return nil
}

// Do invokes `herdr-app do <command> [args...]`.
func (c *Client) Do(ctx context.Context, command string, args ...string) ([]byte, error) {
	fullArgs := make([]string, 0, len(args)+2)
	fullArgs = append(fullArgs, "do", command)
	fullArgs = append(fullArgs, args...)
	stdout, stderr, err := c.runner().Run(ctx, c.bin(), fullArgs...)
	if err != nil {
		return stdout, fmt.Errorf("herdr-app do %s failed: %w (%s)", command, err, strings.TrimSpace(string(stderr)))
	}
	return stdout, nil
}

// SelectSpace selects an existing space by ID.
func (c *Client) SelectSpace(ctx context.Context, spaceID string) error {
	_, err := c.Do(ctx, "space.select", "--id", spaceID)
	return err
}

// FocusAgent focuses an agent terminal in Herdr Desktop.
func (c *Client) FocusAgent(ctx context.Context, terminalAddr string) error {
	_, err := c.Do(ctx, "agent.focus", "--terminal", terminalAddr)
	return err
}

// FindOrCreateSpace finds an existing local space matching folder's realpath or
// creates a new space with `space.new`. When newly created, it returns the
// placeholder tab ID (if the new space started with a single initial shell tab).
func (c *Client) FindOrCreateSpace(ctx context.Context, name, folder string, focus bool) (Space, bool, string, error) {
	target := realPath(folder)
	spaces, err := c.ListSpaces(ctx)
	if err != nil {
		return Space{}, false, "", err
	}
	if existing := matchSpaceByFolder(spaces, target); existing != nil {
		if focus {
			_ = c.SelectSpace(ctx, existing.ID)
		}
		return *existing, false, "", nil
	}

	out, err := c.Do(ctx, "space.new",
		"--name", name,
		"--folder", target,
		"--focus", strconv.FormatBool(focus),
	)
	if err != nil {
		return Space{}, false, "", err
	}

	// Capture returned ID if space.new emits JSON with an id field.
	var createdID string
	var maybeObj struct {
		ID    string `json:"id"`
		Space string `json:"space"`
	}
	if len(bytes.TrimSpace(out)) > 0 && json.Unmarshal(out, &maybeObj) == nil {
		if maybeObj.ID != "" {
			createdID = maybeObj.ID
		} else if maybeObj.Space != "" {
			createdID = maybeObj.Space
		}
	}

	// Poll `herdr-app ls` until the new space appears so we know its ID and initial placeholder tab.
	attempts := c.pollAttempts()
	interval := c.pollInterval()
	for i := 0; i < attempts; i++ {
		if i > 0 {
			if err := c.sleep(ctx, interval); err != nil {
				return Space{}, false, "", err
			}
		}
		spaces, lsErr := c.ListSpaces(ctx)
		if lsErr != nil {
			continue
		}
		var found *Space
		if createdID != "" {
			for j := range spaces {
				if spaces[j].ID == createdID {
					s := spaces[j]
					found = &s
					break
				}
			}
		}
		if found == nil {
			found = matchSpaceByFolder(spaces, target)
		}
		if found != nil {
			placeholder := ""
			if len(found.Tabs) == 1 {
				placeholder = found.Tabs[0].ID
			}
			return *found, true, placeholder, nil
		}
	}

	if createdID != "" {
		return Space{ID: createdID, Name: name, Folder: target}, true, "", nil
	}
	return Space{}, false, "", fmt.Errorf("created Herdr space %q for %s did not appear in herdr-app ls", name, target)
}

// ClosePlaceholderTabWhenReady polls `herdr-app ls` and closes placeholderTabID
// ONLY once terminalAddr appears in spaceID AND the space has at least 2 tabs.
func (c *Client) ClosePlaceholderTabWhenReady(ctx context.Context, spaceID, terminalAddr, placeholderTabID string) (bool, error) {
	if spaceID == "" || terminalAddr == "" || placeholderTabID == "" {
		return false, nil
	}

	attempts := c.pollAttempts()
	interval := c.pollInterval()
	for i := 0; i < attempts; i++ {
		if i > 0 {
			if err := c.sleep(ctx, interval); err != nil {
				return false, err
			}
		}
		spaces, err := c.ListSpaces(ctx)
		if err != nil {
			continue
		}
		var sp *Space
		for j := range spaces {
			if spaces[j].ID == spaceID {
				s := spaces[j]
				sp = &s
				break
			}
		}
		if sp == nil || len(sp.Tabs) < 2 {
			continue
		}

		terminalPresent := false
		placeholderExists := false
		placeholderHasTerminal := false
		for _, tab := range sp.Tabs {
			hasTerm := false
			for _, tt := range tab.Terminals {
				if tt.Terminal == terminalAddr {
					hasTerm = true
					terminalPresent = true
				}
			}
			if tab.ID == placeholderTabID {
				placeholderExists = true
				if hasTerm {
					placeholderHasTerminal = true
				}
			}
		}

		if !placeholderExists {
			return false, nil
		}
		if terminalPresent && !placeholderHasTerminal {
			if _, err := c.Do(ctx, "tab.close", "--id", placeholderTabID, "--confirmed", "true"); err != nil {
				return false, err
			}
			return true, nil
		}
	}

	return false, nil
}

// Status checks whether Herdr Desktop is running via `herdr-app status`.
func (c *Client) Status(ctx context.Context) error {
	_, stderr, err := c.runner().Run(ctx, c.bin(), "status")
	if err != nil {
		return fmt.Errorf("herdr-app status failed: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	return nil
}

// OpenSpaceOptions configures opening a Herdr space during `fm sync`.
type OpenSpaceOptions struct {
	Name             string
	Folder           string
	Argv             []string
	NoFocus          bool
	OpenChangesPanel bool
}

// OpenSpace creates a new Herdr space via `herdr-app do space.new` and
// optionally opens the changes panel.
func (c *Client) OpenSpace(ctx context.Context, opts OpenSpaceOptions) error {
	args := []string{
		"--name", opts.Name,
		"--folder", realPath(opts.Folder),
	}
	if len(opts.Argv) > 0 {
		argvJSON, err := json.Marshal(opts.Argv)
		if err != nil {
			return fmt.Errorf("marshal herdr.argv: %w", err)
		}
		args = append(args, "--argv", string(argvJSON))
	}
	if opts.NoFocus {
		args = append(args, "--focus", "false")
	}
	if _, err := c.Do(ctx, "space.new", args...); err != nil {
		return err
	}
	if opts.OpenChangesPanel {
		if _, err := c.Do(ctx, "layout.select", "--stack", "panel-body", "--child", "changes"); err != nil {
			return err
		}
		if _, err := c.Do(ctx, "layout.show", "--id", "panel"); err != nil {
			return err
		}
	}
	return nil
}

// CloseSpaceByFolder closes the local Herdr space whose realpath folder matches folder.
func (c *Client) CloseSpaceByFolder(ctx context.Context, folder string) (string, error) {
	sp, err := c.FindSpaceByFolder(ctx, folder)
	if err != nil {
		return "", err
	}
	if sp == nil {
		return "", nil
	}
	if _, err := c.Do(ctx, "space.close", "--id", sp.ID, "--confirmed", "true"); err != nil {
		return "", err
	}
	return sp.ID, nil
}
