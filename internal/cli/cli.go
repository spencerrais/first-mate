package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/spencerrais/first-mate/internal/assets"
	"github.com/spencerrais/first-mate/internal/gitwt"
	"github.com/spencerrais/first-mate/internal/hc"
	"github.com/spencerrais/first-mate/internal/herdr"
	"github.com/spencerrais/first-mate/internal/project"
)

// App holds dependencies for executing `fm` CLI commands.
type App struct {
	HC       *hc.Client
	Herdr    *herdr.Client
	Stdout   io.Writer
	Stderr   io.Writer
	Getwd    func() (string, error)
	Getenv   func(string) string
	LookPath func(string) (string, error)
}

// NewApp creates an App wired to real system binaries and stdio.
func NewApp() *App {
	return &App{
		HC:       hc.NewClient(),
		Herdr:    herdr.NewClient(),
		Stdout:   os.Stdout,
		Stderr:   os.Stderr,
		Getwd:    os.Getwd,
		Getenv:   os.Getenv,
		LookPath: exec.LookPath,
	}
}

func (a *App) stdout() io.Writer {
	if a.Stdout != nil {
		return a.Stdout
	}
	return os.Stdout
}

func (a *App) stderr() io.Writer {
	if a.Stderr != nil {
		return a.Stderr
	}
	return os.Stderr
}

func (a *App) cwd() string {
	if a.Getwd != nil {
		if d, err := a.Getwd(); err == nil {
			return d
		}
	}
	d, _ := os.Getwd()
	return d
}

func (a *App) getenv(key string) string {
	if a.Getenv != nil {
		return a.Getenv(key)
	}
	return os.Getenv(key)
}

func (a *App) hcClient() *hc.Client {
	if a.HC != nil {
		return a.HC
	}
	return hc.NewClient()
}

func (a *App) herdrClient() *herdr.Client {
	if a.Herdr != nil {
		return a.Herdr
	}
	return herdr.NewClient()
}

func (a *App) checkBinary(bin string, usesExec bool) error {
	look := a.LookPath
	if look == nil {
		if !usesExec {
			return nil
		}
		look = exec.LookPath
	}
	if _, err := look(bin); err != nil {
		return fmt.Errorf("required binary %q not found in PATH: %w", bin, err)
	}
	return nil
}

func (a *App) writeJSON(v any) error {
	enc := json.NewEncoder(a.stdout())
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// Run dispatches `fm <subcommand> [args...]`.
func (a *App) Run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		a.printUsage()
		return nil
	}
	cmd := args[0]
	rest := args[1:]

	switch cmd {
	case "init":
		return a.runInit(ctx, rest)
	case "open":
		return a.runOpen(ctx, rest)
	case "spawn":
		return a.runSpawn(ctx, rest)
	case "projects":
		return a.runProjects(ctx, rest)
	case "status":
		return a.runStatus(ctx, rest)
	case "remove", "rm":
		return a.runRemove(ctx, rest)
	case "sync":
		return a.runSync(ctx, rest)
	case "setup":
		return a.runSetup(ctx, rest)
	case "-h", "--help", "help":
		a.printUsage()
		return nil
	default:
		return fmt.Errorf("unknown subcommand %q (run `fm --help` for usage)", cmd)
	}
}

func (a *App) printUsage() {
	fmt.Fprintln(a.stdout(), `fm - First Mate multi-repo project orchestrator

Usage:
  fm init <slug> [repos...] [--default-agent agy|codex|pi] [--default-model <model>] [--force]
  fm open [project] [--no-focus]
  fm spawn --repo <repo> --worktree <wt> --task <prompt> [--project <p>] [--branch <b>] [--base <ref>] [--agent agy|codex|pi] [--model <model>] [--name <n>] [--focus] [--visible|--hidden]
  fm projects [--json]
  fm status [project] [--json]
  fm remove --repo <repo> --worktree <wt> [--project <p>] [--delete-branch] [--force]
  fm sync [--project <p>] [--no-focus] [--dry-run] [--json]
  fm setup [--dry-run] [--force]`)
}

type boolFlag interface {
	IsBoolFlag() bool
}

// parseInterspersed parses flags even when positioned after positional arguments.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	known := map[string]bool{} // flag name -> isBool
	fs.VisitAll(func(f *flag.Flag) {
		isBool := false
		if bf, ok := f.Value.(boolFlag); ok && bf.IsBoolFlag() {
			isBool = true
		}
		known[f.Name] = isBool
	})

	var flagArgs []string
	var positionals []string

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positionals = append(positionals, args[i+1:]...)
			break
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			namePart := strings.TrimLeft(arg, "-")
			hasEq := false
			if eq := strings.IndexByte(namePart, '='); eq >= 0 {
				namePart = namePart[:eq]
				hasEq = true
			}
			flagArgs = append(flagArgs, arg)
			if !hasEq {
				if isBool, exists := known[namePart]; exists && !isBool && i+1 < len(args) {
					i++
					flagArgs = append(flagArgs, args[i])
				}
			}
		} else {
			positionals = append(positionals, arg)
		}
	}

	if err := fs.Parse(flagArgs); err != nil {
		return nil, err
	}
	positionals = append(positionals, fs.Args()...)
	return positionals, nil
}

// 1. fm init <slug> [repos...] [--default-agent agy|codex|pi] [--default-model <model>] [--force]
func (a *App) runInit(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(a.stderr())
	defaultAgent := fs.String("default-agent", project.DefaultAgent, "default worker agent (agy|codex|pi)")
	defaultModel := fs.String("default-model", "", "default worker model (e.g. local-glimmer/muse-glimmer-1.5-30b)")
	force := fs.Bool("force", false, "overwrite existing project files")

	pos, err := parseInterspersed(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if len(pos) < 1 {
		return errors.New("usage: fm init <slug> [repos...] [--default-agent agy|codex|pi] [--default-model <model>] [--force]")
	}

	res, err := project.Init(project.InitOptions{
		Slug:         pos[0],
		RepoArgs:     pos[1:],
		DefaultAgent: *defaultAgent,
		DefaultModel: *defaultModel,
		Force:        *force,
		Cwd:          a.cwd(),
	})
	if err != nil {
		return err
	}
	return a.writeJSON(res)
}

// OpenResult is the JSON payload emitted by `fm open`.
type OpenResult struct {
	Project           string           `json:"project"`
	Slug              string           `json:"slug"`
	Dir               string           `json:"dir"`
	AgentsMDCreated   bool             `json:"agents_md_created"`
	SpaceID           string           `json:"space_id"`
	SpaceName         string           `json:"space_name"`
	SpaceCreated      bool             `json:"space_created"`
	PlaceholderClosed bool             `json:"placeholder_closed"`
	TerminalID        string           `json:"terminal_id"`
	TerminalName      string           `json:"terminal_name"`
	Reused            bool             `json:"reused"`
	FirstMessage      *hc.FirstMessage `json:"first_message,omitempty"`
}

// 2. fm open [project] [--no-focus]
func (a *App) runOpen(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("open", flag.ContinueOnError)
	fs.SetOutput(a.stderr())
	noFocus := fs.Bool("no-focus", false, "do not focus the Herdr space or controller")

	pos, err := parseInterspersed(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	projectArg := ""
	if len(pos) > 0 {
		projectArg = pos[0]
	}

	proj, err := project.Resolve(projectArg, a.cwd())
	if err != nil {
		return err
	}
	agentsCreated, err := project.EnsureAgentsMD(proj.Dir)
	if err != nil {
		return err
	}

	focus := !*noFocus
	spaceName := "fm:" + proj.Name
	space, spaceCreated, placeholderTabID, err := a.herdrClient().FindOrCreateSpace(ctx, spaceName, proj.Dir, focus)
	if err != nil {
		return err
	}

	// Check if a live controller for this project is already running.
	if liveTerms, listErr := a.hcClient().ListWithLabels(ctx, false); listErr == nil {
		for _, t := range liveTerms {
			if t.State != "" && t.State != "live" {
				continue
			}
			if matchesProjectLabel(t.Labels["project"], proj) && t.Labels["role"] == "first-mate" {
				if focus {
					_ = a.herdrClient().FocusAgent(ctx, t.Address)
				}
				return a.writeJSON(OpenResult{
					Project:           proj.Name,
					Slug:              proj.Slug,
					Dir:               proj.Dir,
					AgentsMDCreated:   agentsCreated,
					SpaceID:           space.ID,
					SpaceName:         space.Name,
					SpaceCreated:      spaceCreated,
					PlaceholderClosed: false,
					TerminalID:        t.Address,
					TerminalName:      t.Name,
					Reused:            true,
				})
			}
		}
	}

	termName := hc.SanitizeName("fm-" + proj.Name)
	initPrompt := buildControllerInitPrompt(proj)
	labels := []string{
		"project=" + proj.Name,
		"role=first-mate",
		"herdr.space=" + space.ID,
	}

	runOpts := hc.RunOptions{
		BG:       true,
		NoParent: true,
		Keep:     true,
		Cwd:      proj.Dir,
		Name:     termName,
		Labels:   labels,
	}

	var firstMsg *hc.FirstMessage
	isDefaultFirstMate := proj.ControllerTemplate == "" || proj.ControllerTemplate == project.DefaultControllerTemplate
	if isDefaultFirstMate {
		argv := []string{"agy"}
		for _, r := range proj.Repos {
			if r.Path != "" {
				argv = append(argv, "--add-dir", r.Path)
			}
		}
		argv = append(argv, "-i", initPrompt)
		runOpts.Argv = argv
	} else {
		runOpts.Template = proj.ControllerTemplate
		runOpts.Task = initPrompt
	}

	term, err := a.hcClient().Run(ctx, runOpts)
	if err != nil {
		return err
	}

	if isDefaultFirstMate {
		firstMsg = &hc.FirstMessage{Sent: true}
	} else {
		firstMsg = a.hcClient().EnsureFirstMessageSent(ctx, term, initPrompt)
	}

	placeholderClosed := false
	if spaceCreated && placeholderTabID != "" {
		closed, _ := a.herdrClient().ClosePlaceholderTabWhenReady(ctx, space.ID, term.Address, placeholderTabID)
		placeholderClosed = closed
	}

	return a.writeJSON(OpenResult{
		Project:           proj.Name,
		Slug:              proj.Slug,
		Dir:               proj.Dir,
		AgentsMDCreated:   agentsCreated,
		SpaceID:           space.ID,
		SpaceName:         space.Name,
		SpaceCreated:      spaceCreated,
		PlaceholderClosed: placeholderClosed,
		TerminalID:        term.Address,
		TerminalName:      term.Name,
		Reused:            false,
		FirstMessage:      firstMsg,
	})
}

func buildControllerInitPrompt(proj *project.Project) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are starting as the First Mate controller for project %q in %s.\n", proj.Name, proj.Dir)
	b.WriteString("Read AGENTS.md, project.toml, and CONTEXT.md in $PWD to orient yourself on the project's member repositories, conventions, and goals.")
	if len(proj.Repos) > 0 {
		names := make([]string, 0, len(proj.Repos))
		for _, r := range proj.Repos {
			names = append(names, r.Name)
		}
		fmt.Fprintf(&b, "\nConfigured repositories: %s.", strings.Join(names, ", "))
	}
	b.WriteString("\nWait for the user's instructions and summarize your readiness concisely.")
	return b.String()
}

// SpawnResult is the JSON payload emitted by `fm spawn`.
type SpawnResult struct {
	Project           string           `json:"project"`
	Repo              string           `json:"repo"`
	Worktree          string           `json:"worktree"`
	Branch            string           `json:"branch"`
	Path              string           `json:"path"`
	WorktreeCreated   bool             `json:"worktree_created"`
	ReusedBranch      bool             `json:"reused_branch"`
	EnvCopied         bool             `json:"env_copied"`
	Agent             string           `json:"agent"`
	Model             string           `json:"model,omitempty"`
	TerminalID        string           `json:"terminal_id"`
	TerminalName      string           `json:"terminal_name"`
	Parent            string           `json:"parent,omitempty"`
	Visible           bool             `json:"visible"`
	SpaceID           string           `json:"space_id,omitempty"`
	SpaceName         string           `json:"space_name,omitempty"`
	SpaceCreated      bool             `json:"space_created"`
	PlaceholderClosed bool             `json:"placeholder_closed"`
	FirstMessage      *hc.FirstMessage `json:"first_message,omitempty"`
}

// 3. fm spawn --repo <repo> --worktree <wt> --task <prompt> [--project <p>] [--branch <b>] [--base <ref>] [--agent agy|codex|pi] [--model <model>] [--name <n>] [--focus] [--visible|--hidden]
func (a *App) runSpawn(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("spawn", flag.ContinueOnError)
	fs.SetOutput(a.stderr())
	repoArg := fs.String("repo", "", "target repository name or path")
	worktreeArg := fs.String("worktree", "", "worktree directory name")
	taskArg := fs.String("task", "", "task prompt for the worker")
	projectArg := fs.String("project", "", "project slug or path (default: detect from cwd)")
	branchArg := fs.String("branch", "", "git branch name (default: worktree name)")
	baseArg := fs.String("base", "", "base git ref when creating a new branch")
	agentArg := fs.String("agent", "", "worker agent (agy|codex|pi)")
	modelArg := fs.String("model", "", "worker model override (e.g. local-glimmer/muse-glimmer-1.5-30b)")
	nameArg := fs.String("name", "", "hc terminal name override")
	focus := fs.Bool("focus", false, "focus the worker space or agent")
	visibleFlag := fs.Bool("visible", false, "create/show a Herdr space for the worktree")
	hiddenFlag := fs.Bool("hidden", false, "do not create a Herdr space for the worktree")

	if _, err := parseInterspersed(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *visibleFlag && *hiddenFlag {
		return errors.New("--visible and --hidden cannot both be set")
	}
	if strings.TrimSpace(*repoArg) == "" {
		return errors.New("--repo is required")
	}
	if strings.TrimSpace(*worktreeArg) == "" {
		return errors.New("--worktree is required")
	}
	if strings.TrimSpace(*taskArg) == "" {
		return errors.New("--task is required")
	}

	proj, err := project.Resolve(*projectArg, a.cwd())
	if err != nil {
		return err
	}
	repo, err := project.ResolveRepo(proj, *repoArg, a.cwd())
	if err != nil {
		return err
	}

	agent := strings.TrimSpace(*agentArg)
	agentOverridden := agent != ""
	if agent == "" {
		agent = proj.DefaultAgent
	}
	if agent == "" {
		agent = project.DefaultAgent
	}
	if err := project.ValidateAgent(agent); err != nil {
		return err
	}

	model := strings.TrimSpace(*modelArg)
	if model == "" && (!agentOverridden || agent == proj.DefaultAgent) {
		model = proj.DefaultModel
	}

	visible := proj.ShowWorktreeSpaces
	switch {
	case *visibleFlag:
		visible = true
	case *hiddenFlag:
		visible = false
	case *focus:
		visible = true
	}

	// Pre-flight check required binaries BEFORE creating any git worktree so a
	// missing binary never leaves a half-created worktree behind.
	hcClient := a.hcClient()
	if err := a.checkBinary(hcClient.Binary(), hcClient.UsesExec()); err != nil {
		return err
	}
	herdrClient := a.herdrClient()
	if visible {
		if err := a.checkBinary(herdrClient.Binary(), herdrClient.UsesExec()); err != nil {
			return err
		}
	}

	wtRes, err := gitwt.CreateWorktree(ctx, gitwt.CreateOptions{
		RepoRoot: repo.Path,
		Worktree: *worktreeArg,
		Branch:   *branchArg,
		Base:     *baseArg,
	})
	if err != nil {
		return err
	}

	var spaceID, spaceName, placeholderTabID string
	var spaceCreated bool
	if visible {
		if wtRes.IsDefaultBranch {
			spaceName = repo.Name + "--" + wtRes.Worktree
		} else {
			spaceName = wtRes.Worktree
		}
		sp, created, placeholder, err := a.herdrClient().FindOrCreateSpace(ctx, spaceName, wtRes.Path, *focus)
		if err != nil {
			return err
		}
		spaceID = sp.ID
		spaceName = sp.Name
		spaceCreated = created
		placeholderTabID = placeholder
	}

	parentID := strings.TrimSpace(a.getenv("HC_TERMINAL_ID"))
	workerName := strings.TrimSpace(*nameArg)
	if workerName == "" {
		workerName = repo.Name + "-" + wtRes.Worktree
	}
	workerName = hc.SanitizeName(workerName)

	labels := []string{
		"project=" + proj.Name,
		"repo=" + repo.Name,
		"worktree=" + wtRes.Worktree,
		"branch=" + wtRes.Branch,
		"agent=" + agent,
		"role=worker",
	}
	if model != "" {
		labels = append(labels, "model="+model)
	}
	if spaceID != "" {
		labels = append(labels, "herdr.space="+spaceID)
	}

	taskBody := buildWorkerTaskBody(proj.Name, repo.Name, wtRes, *taskArg, parentID)
	runOpts := hc.RunOptions{
		BG:     true,
		Keep:   true,
		Cwd:    wtRes.Path,
		Name:   workerName,
		Parent: parentID,
		Labels: labels,
	}

	var firstMsg *hc.FirstMessage
	switch agent {
	case "agy":
		rules, err := assets.TemplateBody("worker-agy")
		if err != nil {
			return err
		}
		fullPrompt := rules + "\n\n" + taskBody
		runOpts.Argv = []string{"agy", "-i", fullPrompt}
	case "codex":
		rules, err := assets.TemplateBody("worker-codex")
		if err != nil {
			return err
		}
		fullPrompt := rules + "\n\n" + taskBody
		argv := []string{"codex", "--no-daemon"}
		if model != "" {
			argv = append(argv, "--model", model)
		}
		argv = append(argv, "--", fullPrompt)
		runOpts.Argv = argv
	case "pi":
		rules, err := assets.TemplateBody("worker-pi")
		if err != nil {
			return err
		}
		argv := []string{"pi"}
		if model != "" {
			argv = append(argv, "--model", model)
		}
		argv = append(argv, "--append-system-prompt", rules, "--", taskBody)
		runOpts.Argv = argv
	}

	term, err := a.hcClient().Run(ctx, runOpts)
	if err != nil {
		return err
	}

	if len(runOpts.Argv) > 0 {
		firstMsg = &hc.FirstMessage{Sent: true}
	} else {
		firstMsg = a.hcClient().EnsureFirstMessageSent(ctx, term, taskBody)
	}

	placeholderClosed := false
	if visible && spaceCreated && placeholderTabID != "" {
		closed, _ := a.herdrClient().ClosePlaceholderTabWhenReady(ctx, spaceID, term.Address, placeholderTabID)
		placeholderClosed = closed
	}
	if !visible && *focus {
		_ = a.herdrClient().FocusAgent(ctx, term.Address)
	}

	return a.writeJSON(SpawnResult{
		Project:           proj.Name,
		Repo:              repo.Name,
		Worktree:          wtRes.Worktree,
		Branch:            wtRes.Branch,
		Path:              wtRes.Path,
		WorktreeCreated:   wtRes.Created,
		ReusedBranch:      wtRes.ReusedBranch,
		EnvCopied:         wtRes.EnvCopied,
		Agent:             agent,
		Model:             model,
		TerminalID:        term.Address,
		TerminalName:      term.Name,
		Parent:            parentID,
		Visible:           visible,
		SpaceID:           spaceID,
		SpaceName:         spaceName,
		SpaceCreated:      spaceCreated,
		PlaceholderClosed: placeholderClosed,
		FirstMessage:      firstMsg,
	})
}

func buildWorkerTaskBody(projectSlug, repoName string, wt *gitwt.CreateResult, task, parentID string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Project: %s | Repo: %s | Worktree: %s (branch: %s) | Path: %s\n\n",
		projectSlug, repoName, wt.Worktree, wt.Branch, wt.Path)
	b.WriteString(strings.TrimSpace(task))
	if parentID != "" {
		fmt.Fprintf(&b, "\n\nWhen done, stuck, or needing clarification, report back with: hc send %s \"<concise update or question>\"", parentID)
	}
	return b.String()
}

// 4. fm projects [--json]
func (a *App) runProjects(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("projects", flag.ContinueOnError)
	fs.SetOutput(a.stderr())
	asJSON := fs.Bool("json", false, "output JSON")

	if _, err := parseInterspersed(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	list, err := project.List()
	if err != nil {
		return err
	}
	if *asJSON {
		return a.writeJSON(list)
	}

	tw := tabwriter.NewWriter(a.stdout(), 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "SLUG\tAGENT\tSPACES\tREPOS\tDIR")
	for _, p := range list.Projects {
		repoNames := make([]string, 0, len(p.Repos))
		for _, r := range p.Repos {
			repoNames = append(repoNames, r.Name)
		}
		fmt.Fprintf(tw, "%s\t%s\t%t\t%s\t%s\n",
			p.Slug, p.DefaultAgent, p.ShowWorktreeSpaces, strings.Join(repoNames, ","), p.Dir)
	}
	return tw.Flush()
}

// StatusTerminal is a normalized terminal entry emitted by `fm status --json`.
type StatusTerminal struct {
	Address  string            `json:"address"`
	Name     string            `json:"name,omitempty"`
	Role     string            `json:"role,omitempty"`
	Repo     string            `json:"repo,omitempty"`
	Worktree string            `json:"worktree,omitempty"`
	Branch   string            `json:"branch,omitempty"`
	Agent    string            `json:"agent,omitempty"`
	Model    string            `json:"model,omitempty"`
	State    string            `json:"state,omitempty"`
	Status   string            `json:"status,omitempty"`
	Parent   string            `json:"parent,omitempty"`
	Where    string            `json:"where,omitempty"`
	Cwd      string            `json:"cwd,omitempty"`
	Labels   map[string]string `json:"labels,omitempty"`
}

// StatusReport is the JSON payload emitted by `fm status --json`.
type StatusReport struct {
	Project   string           `json:"project"`
	Slug      string           `json:"slug"`
	Terminals []StatusTerminal `json:"terminals"`
}

// 5. fm status [project] [--json]
func (a *App) runStatus(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(a.stderr())
	asJSON := fs.Bool("json", false, "output JSON")

	pos, err := parseInterspersed(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	projectArg := ""
	if len(pos) > 0 {
		projectArg = pos[0]
	}

	proj, err := project.Resolve(projectArg, a.cwd())
	if err != nil {
		return err
	}

	terms, err := a.hcClient().ListWithLabels(ctx, false)
	if err != nil {
		return err
	}

	filtered := make([]StatusTerminal, 0, len(terms))
	for _, t := range terms {
		if t.State != "" && t.State != "live" {
			continue
		}
		if !matchesProjectLabel(t.Labels["project"], proj) {
			continue
		}
		agent := t.Labels["agent"]
		if agent == "" {
			agent = t.Agent
		}
		filtered = append(filtered, StatusTerminal{
			Address:  t.Address,
			Name:     t.Name,
			Role:     t.Labels["role"],
			Repo:     t.Labels["repo"],
			Worktree: t.Labels["worktree"],
			Branch:   t.Labels["branch"],
			Agent:    agent,
			Model:    t.Labels["model"],
			State:    t.State,
			Status:   t.Status.StateString(),
			Parent:   t.Parent,
			Where:    t.Where,
			Cwd:      t.Cwd,
			Labels:   t.Labels,
		})
	}

	sort.Slice(filtered, func(i, j int) bool {
		ri := 1
		if filtered[i].Role == "first-mate" {
			ri = 0
		}
		rj := 1
		if filtered[j].Role == "first-mate" {
			rj = 0
		}
		if ri != rj {
			return ri < rj
		}
		if filtered[i].Name != filtered[j].Name {
			return filtered[i].Name < filtered[j].Name
		}
		return filtered[i].Address < filtered[j].Address
	})

	if *asJSON {
		return a.writeJSON(StatusReport{
			Project:   proj.Name,
			Slug:      proj.Slug,
			Terminals: filtered,
		})
	}

	tw := tabwriter.NewWriter(a.stdout(), 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tROLE\tREPO\tWORKTREE\tAGENT\tSTATUS\tPARENT\tCWD")
	for _, t := range filtered {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			t.Address, dash(t.Name), dash(t.Role), dash(t.Repo), dash(t.Worktree),
			dash(t.Agent), dash(t.Status), dash(t.Parent), dash(t.Cwd))
	}
	return tw.Flush()
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// RemoveReport is the JSON payload emitted by `fm remove`.
type RemoveReport struct {
	Project             string   `json:"project,omitempty"`
	Repo                string   `json:"repo"`
	Worktree            string   `json:"worktree"`
	Path                string   `json:"path"`
	Branch              string   `json:"branch,omitempty"`
	TerminalsRemoved    []string `json:"terminals_removed"`
	SpaceClosed         string   `json:"space_closed,omitempty"`
	WorktreeRemoved     bool     `json:"worktree_removed"`
	BranchDeleted       bool     `json:"branch_deleted"`
	BranchDeletedForced bool     `json:"branch_deleted_forced"`
	BranchKeptReason    string   `json:"branch_kept_reason,omitempty"`
	Warnings            []string `json:"warnings,omitempty"`
}

// 6. fm remove --repo <repo> --worktree <wt> [--project <p>] [--delete-branch] [--force]
func (a *App) runRemove(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("remove", flag.ContinueOnError)
	fs.SetOutput(a.stderr())
	repoArg := fs.String("repo", "", "target repository name or path")
	worktreeArg := fs.String("worktree", "", "worktree directory name")
	projectArg := fs.String("project", "", "project slug or path (default: detect from cwd)")
	deleteBranch := fs.Bool("delete-branch", false, "force-delete the local branch even if unmerged")
	force := fs.Bool("force", false, "remove even if the worktree has uncommitted changes")

	if _, err := parseInterspersed(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if strings.TrimSpace(*repoArg) == "" {
		return errors.New("--repo is required")
	}
	if strings.TrimSpace(*worktreeArg) == "" {
		return errors.New("--worktree is required")
	}

	var proj *project.Project
	if strings.TrimSpace(*projectArg) != "" {
		var err error
		proj, err = project.Resolve(*projectArg, a.cwd())
		if err != nil {
			return err
		}
	} else {
		if p, err := project.Resolve("", a.cwd()); err == nil {
			proj = p
		}
	}

	repo, err := project.ResolveRepo(proj, *repoArg, a.cwd())
	if err != nil {
		return err
	}

	// Refuse dirty or primary worktrees BEFORE killing terminals or closing Herdr spaces.
	_, wt, err := gitwt.CheckRemovable(ctx, repo.Path, *worktreeArg, *force)
	if err != nil {
		return err
	}

	report := RemoveReport{
		Repo:             repo.Name,
		Worktree:         *worktreeArg,
		Path:             wt.Path,
		TerminalsRemoved: []string{},
	}
	if proj != nil {
		report.Project = proj.Name
	}

	// Kill and remove matching live hc terminals.
	wtReal := project.RealPath(wt.Path)
	terms, listErr := a.hcClient().ListWithLabels(ctx, false)
	if listErr != nil {
		report.Warnings = append(report.Warnings, fmt.Sprintf("hc ls failed: %v", listErr))
	} else {
		for _, t := range terms {
			if !terminalMatchesWorktree(t, proj, repo.Name, *worktreeArg, wtReal) {
				continue
			}
			if t.State == "" || t.State == "live" {
				if killErr := a.hcClient().Kill(ctx, t.Address); killErr != nil {
					report.Warnings = append(report.Warnings, fmt.Sprintf("hc kill %s: %v", t.Address, killErr))
				}
			}
			if rmErr := a.hcClient().Remove(ctx, t.Address); rmErr != nil {
				// Best-effort: terminal may have --rm or already been pruned.
				report.Warnings = append(report.Warnings, fmt.Sprintf("hc rm %s: %v", t.Address, rmErr))
			}
			report.TerminalsRemoved = append(report.TerminalsRemoved, t.Address)
		}
	}

	// Close matching Herdr space by realpath folder.
	closedSpaceID, spaceErr := a.herdrClient().CloseSpaceByFolder(ctx, wtReal)
	if spaceErr != nil {
		report.Warnings = append(report.Warnings, fmt.Sprintf("herdr space close: %v", spaceErr))
	} else {
		report.SpaceClosed = closedSpaceID
	}

	// Remove git worktree and handle local branch deletion.
	gitRes, err := gitwt.RemoveWorktree(ctx, gitwt.RemoveOptions{
		RepoRoot:     repo.Path,
		Worktree:     *worktreeArg,
		DeleteBranch: *deleteBranch,
		Force:        *force,
	})
	if err != nil {
		return err
	}

	report.Branch = gitRes.Branch
	report.WorktreeRemoved = gitRes.WorktreeRemoved
	report.BranchDeleted = gitRes.BranchDeleted
	report.BranchDeletedForced = gitRes.BranchDeletedForced
	report.BranchKeptReason = gitRes.BranchKeptReason

	return a.writeJSON(report)
}

func matchesProjectLabel(label string, proj *project.Project) bool {
	if proj == nil || label == "" {
		return false
	}
	return label == proj.Name || label == proj.Slug
}

func terminalMatchesWorktree(t hc.Terminal, proj *project.Project, repoName, worktreeName, wtReal string) bool {
	if t.Cwd != "" && project.RealPath(t.Cwd) == wtReal {
		return true
	}
	if t.Labels["worktree"] != worktreeName {
		return false
	}
	if lblRepo := t.Labels["repo"]; lblRepo != "" && lblRepo != repoName {
		return false
	}
	if proj != nil {
		if lblProj := t.Labels["project"]; lblProj != "" && !matchesProjectLabel(lblProj, proj) {
			return false
		}
	}
	return true
}

// 7. fm setup [--dry-run] [--force]
func (a *App) runSetup(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	fs.SetOutput(a.stderr())
	dryRun := fs.Bool("dry-run", false, "preview changes without writing files")
	force := fs.Bool("force", false, "overwrite existing files when content differs")

	if _, err := parseInterspersed(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	report, err := assets.Install(assets.InstallOptions{
		DryRun: *dryRun,
		Force:  *force,
	})
	if err != nil {
		return err
	}
	return a.writeJSON(report)
}
