package project

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/spencerrais/first-mate/internal/assets"
)

const (
	DefaultAgent              = "agy"
	DefaultControllerTemplate = "first-mate"
)

// Repo represents a member repository of a First Mate project.
type Repo struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// Project represents a loaded First Mate project workspace.
type Project struct {
	Slug               string `json:"slug"`
	Name               string `json:"name"`
	Dir                string `json:"dir"`
	ShowWorktreeSpaces bool   `json:"show_worktree_spaces"`
	DefaultAgent       string `json:"default_agent"`
	DefaultModel       string `json:"default_model,omitempty"`
	ControllerTemplate string `json:"-"`
	Repos              []Repo `json:"repos"`
}

// ProjectsList is the JSON payload emitted by `fm projects --json`.
type ProjectsList struct {
	ProjectsDir string    `json:"projects_dir"`
	Projects    []Project `json:"projects"`
}

// InitOptions configures `fm init`.
type InitOptions struct {
	Slug         string
	RepoArgs     []string
	DefaultAgent string
	DefaultModel string
	Force        bool
	Cwd          string
}

// InitResult is the JSON payload emitted by `fm init`.
type InitResult struct {
	Slug               string `json:"slug"`
	Name               string `json:"name"`
	Dir                string `json:"dir"`
	ProjectTOML        string `json:"project_toml"`
	ContextMD          string `json:"context_md"`
	AgentsMD           string `json:"agents_md"`
	DefaultAgent       string `json:"default_agent"`
	DefaultModel       string `json:"default_model,omitempty"`
	ControllerTemplate string `json:"controller_template"`
	ShowWorktreeSpaces bool   `json:"show_worktree_spaces"`
	Repos              []Repo `json:"repos"`
	Created            bool   `json:"created"`
}

// ExpandHome replaces a leading "~" or "~/" with the user's home directory.
func ExpandHome(p string) string {
	if p == "" || p[0] != '~' {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return p
	}
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		return filepath.Join(home, p[2:])
	}
	return p
}

// WorkDir returns the base directory for repositories (UTREE_WORK_DIR or ~/Work).
func WorkDir() (string, error) {
	if v := strings.TrimSpace(os.Getenv("UTREE_WORK_DIR")); v != "" {
		return filepath.Clean(ExpandHome(v)), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, "Work"), nil
}

// ProjectsDir returns the base directory for First Mate projects
// (FIRST_MATE_PROJECTS_DIR, else <UTREE_WORK_DIR>/projects, else ~/Work/projects).
func ProjectsDir() (string, error) {
	if v := strings.TrimSpace(os.Getenv("FIRST_MATE_PROJECTS_DIR")); v != "" {
		return filepath.Clean(ExpandHome(v)), nil
	}
	workDir, err := WorkDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(workDir, "projects"), nil
}

// ValidateAgent verifies an agent name is supported ("agy", "codex", or "pi").
func ValidateAgent(agent string) error {
	switch agent {
	case "agy", "codex", "pi":
		return nil
	default:
		return fmt.Errorf("unsupported agent %q (expected agy, codex, or pi)", agent)
	}
}

// RealPath resolves symlinks when possible and always returns a cleaned absolute path.
func RealPath(p string) string {
	if p == "" {
		return ""
	}
	abs, err := filepath.Abs(ExpandHome(p))
	if err == nil {
		p = abs
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(p)
}

type rawProjectMeta struct {
	Name               string `toml:"name"`
	DefaultAgent       string `toml:"default_agent"`
	DefaultModel       string `toml:"default_model"`
	ControllerTemplate string `toml:"controller_template"`
	ShowWorktreeSpaces *bool  `toml:"show_worktree_spaces"`
}

type rawProjectConfig struct {
	Project            *rawProjectMeta `toml:"project"`
	Name               string          `toml:"name"`
	DefaultAgent       string          `toml:"default_agent"`
	DefaultModel       string          `toml:"default_model"`
	ControllerTemplate string          `toml:"controller_template"`
	ShowWorktreeSpaces *bool           `toml:"show_worktree_spaces"`
	Repos              any             `toml:"repos"`
}

// Load reads a First Mate project from projectDir.
func Load(projectDir string) (*Project, error) {
	dir := RealPath(projectDir)
	tomlPath := filepath.Join(dir, "project.toml")
	var raw rawProjectConfig
	if _, err := toml.DecodeFile(tomlPath, &raw); err != nil {
		return nil, fmt.Errorf("load %s: %w", tomlPath, err)
	}

	slug := filepath.Base(dir)

	name := strings.TrimSpace(raw.Name)
	defaultAgent := strings.TrimSpace(raw.DefaultAgent)
	defaultModel := strings.TrimSpace(raw.DefaultModel)
	controllerTemplate := strings.TrimSpace(raw.ControllerTemplate)
	showSpaces := true
	if raw.ShowWorktreeSpaces != nil {
		showSpaces = *raw.ShowWorktreeSpaces
	}

	if raw.Project != nil {
		if v := strings.TrimSpace(raw.Project.Name); v != "" {
			name = v
		}
		if v := strings.TrimSpace(raw.Project.DefaultAgent); v != "" {
			defaultAgent = v
		}
		if v := strings.TrimSpace(raw.Project.DefaultModel); v != "" {
			defaultModel = v
		}
		if v := strings.TrimSpace(raw.Project.ControllerTemplate); v != "" {
			controllerTemplate = v
		}
		if raw.Project.ShowWorktreeSpaces != nil {
			showSpaces = *raw.Project.ShowWorktreeSpaces
		}
	}

	if name == "" {
		name = slug
	}
	if defaultAgent == "" {
		defaultAgent = DefaultAgent
	}
	if controllerTemplate == "" {
		controllerTemplate = DefaultControllerTemplate
	}

	workDir, _ := WorkDir()
	repoMap := map[string]string{}

	// 1. Parse repos from project.toml (supports map[string]string, map[string]{path}, []{name,path}, []string).
	if raw.Repos != nil {
		switch v := raw.Repos.(type) {
		case map[string]any:
			for k, val := range v {
				switch entry := val.(type) {
				case string:
					if strings.TrimSpace(entry) != "" {
						repoMap[k] = resolveConfigRepoPath(entry, dir, workDir)
					}
				case map[string]any:
					if p, ok := entry["path"].(string); ok && strings.TrimSpace(p) != "" {
						repoMap[k] = resolveConfigRepoPath(p, dir, workDir)
					}
				}
			}
		case []map[string]any:
			for _, item := range v {
				n, _ := item["name"].(string)
				p, _ := item["path"].(string)
				if n == "" && p != "" {
					n = filepath.Base(RealPath(p))
				}
				if n != "" && p != "" {
					repoMap[n] = resolveConfigRepoPath(p, dir, workDir)
				}
			}
		case []any:
			for _, item := range v {
				switch entry := item.(type) {
				case string:
					if strings.TrimSpace(entry) == "" {
						continue
					}
					rp := resolveConfigRepoPath(entry, dir, workDir)
					n := filepath.Base(rp)
					if !strings.ContainsAny(entry, `/\`) {
						n = entry
					}
					repoMap[n] = rp
				case map[string]any:
					n, _ := entry["name"].(string)
					p, _ := entry["path"].(string)
					if n == "" && p != "" {
						n = filepath.Base(RealPath(p))
					}
					if n != "" && p != "" {
						repoMap[n] = resolveConfigRepoPath(p, dir, workDir)
					}
				}
			}
		}
	}

	// 2. Also inspect <project_dir>/repos/* symlinks or subdirectories.
	reposDir := filepath.Join(dir, "repos")
	if entries, err := os.ReadDir(reposDir); err == nil {
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			if _, exists := repoMap[entry.Name()]; exists {
				continue
			}
			full := filepath.Join(reposDir, entry.Name())
			target := RealPath(full)
			repoMap[entry.Name()] = target
		}
	}

	repos := make([]Repo, 0, len(repoMap))
	for k, p := range repoMap {
		repos = append(repos, Repo{Name: k, Path: p})
	}
	sort.Slice(repos, func(i, j int) bool {
		return repos[i].Name < repos[j].Name
	})

	return &Project{
		Slug:               slug,
		Name:               name,
		Dir:                dir,
		ShowWorktreeSpaces: showSpaces,
		DefaultAgent:       defaultAgent,
		DefaultModel:       defaultModel,
		ControllerTemplate: controllerTemplate,
		Repos:              repos,
	}, nil
}

func resolveConfigRepoPath(rawPath, projectDir, workDir string) string {
	p := ExpandHome(strings.TrimSpace(rawPath))
	if filepath.IsAbs(p) {
		return RealPath(p)
	}
	// Check symlink inside project's repos/ first for bare names.
	if !strings.ContainsAny(p, `/\`) {
		candidate := filepath.Join(projectDir, "repos", p)
		if _, err := os.Stat(candidate); err == nil {
			return RealPath(candidate)
		}
		if workDir != "" {
			wCandidate := filepath.Join(workDir, p)
			if _, err := os.Stat(wCandidate); err == nil {
				return RealPath(wCandidate)
			}
			return filepath.Clean(wCandidate)
		}
	}
	return RealPath(filepath.Join(projectDir, p))
}

// List enumerates all projects under ProjectsDir().
func List() (*ProjectsList, error) {
	projectsDir, err := ProjectsDir()
	if err != nil {
		return nil, err
	}
	out := &ProjectsList{
		ProjectsDir: projectsDir,
		Projects:    make([]Project, 0),
	}
	entries, err := os.ReadDir(projectsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, fmt.Errorf("read projects dir %s: %w", projectsDir, err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		dir := filepath.Join(projectsDir, entry.Name())
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, "project.toml")); err != nil {
			continue
		}
		p, err := Load(dir)
		if err != nil {
			continue
		}
		out.Projects = append(out.Projects, *p)
	}
	sort.Slice(out.Projects, func(i, j int) bool {
		return out.Projects[i].Slug < out.Projects[j].Slug
	})
	return out, nil
}

// Resolve finds a project by explicit slug/path, or by walking up from cwd.
func Resolve(projectArg, cwd string) (*Project, error) {
	if strings.TrimSpace(projectArg) != "" {
		arg := ExpandHome(strings.TrimSpace(projectArg))
		// Direct path containing project.toml?
		if _, err := os.Stat(filepath.Join(arg, "project.toml")); err == nil {
			return Load(arg)
		}
		projectsDir, err := ProjectsDir()
		if err != nil {
			return nil, err
		}
		candidate := filepath.Join(projectsDir, arg)
		if _, err := os.Stat(filepath.Join(candidate, "project.toml")); err == nil {
			return Load(candidate)
		}
		// Fallback: match by configured [project] name across PROJECTS_DIR.
		if list, err := List(); err == nil && list != nil {
			for i := range list.Projects {
				if list.Projects[i].Name == arg {
					p := list.Projects[i]
					return &p, nil
				}
			}
		}
		return nil, fmt.Errorf("project %q not found in %s", projectArg, projectsDir)
	}

	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return nil, fmt.Errorf("determine working directory: %w", err)
		}
	}
	dir := RealPath(cwd)
	for {
		if _, err := os.Stat(filepath.Join(dir, "project.toml")); err == nil {
			return Load(dir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return nil, errors.New("no project specified and no project.toml found in current directory or parents")
}

// ResolveRepo resolves a repo argument (name in project, symlink in repos/, path, or WorkDir/<name>).
func ResolveRepo(proj *Project, repoArg, cwd string) (Repo, error) {
	arg := strings.TrimSpace(repoArg)
	if arg == "" {
		return Repo{}, errors.New("repo is required")
	}

	if proj != nil {
		for _, r := range proj.Repos {
			if r.Name == arg {
				return r, nil
			}
		}
		symlinkPath := filepath.Join(proj.Dir, "repos", arg)
		if info, err := os.Stat(symlinkPath); err == nil && info.IsDir() {
			return Repo{Name: arg, Path: RealPath(symlinkPath)}, nil
		}
	}

	expanded := ExpandHome(arg)
	if filepath.IsAbs(expanded) || strings.ContainsAny(expanded, `/\`) || strings.HasPrefix(expanded, ".") {
		candidate := expanded
		if !filepath.IsAbs(candidate) && cwd != "" {
			candidate = filepath.Join(cwd, candidate)
		}
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			rp := RealPath(candidate)
			return Repo{Name: filepath.Base(rp), Path: rp}, nil
		}
		return Repo{}, fmt.Errorf("repo directory not found: %s", arg)
	}

	if workDir, err := WorkDir(); err == nil {
		candidate := filepath.Join(workDir, arg)
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return Repo{Name: arg, Path: RealPath(candidate)}, nil
		}
	}

	if cwd != "" {
		candidate := filepath.Join(cwd, arg)
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			rp := RealPath(candidate)
			return Repo{Name: arg, Path: rp}, nil
		}
	}

	return Repo{}, fmt.Errorf("repo %q not found", arg)
}

// Init scaffolds a new First Mate project directory.
func Init(opts InitOptions) (*InitResult, error) {
	slug := strings.TrimSpace(opts.Slug)
	if slug == "" || slug == "." || slug == ".." || strings.ContainsAny(slug, `/\`) {
		return nil, fmt.Errorf("invalid project slug %q", opts.Slug)
	}

	agent := strings.TrimSpace(opts.DefaultAgent)
	if agent == "" {
		agent = DefaultAgent
	}
	if err := ValidateAgent(agent); err != nil {
		return nil, err
	}
	model := strings.TrimSpace(opts.DefaultModel)

	projectsDir, err := ProjectsDir()
	if err != nil {
		return nil, err
	}
	projectDir := filepath.Join(projectsDir, slug)
	tomlPath := filepath.Join(projectDir, "project.toml")
	contextPath := filepath.Join(projectDir, "CONTEXT.md")
	agentsPath := filepath.Join(projectDir, "AGENTS.md")
	reposDir := filepath.Join(projectDir, "repos")

	existed := false
	if _, err := os.Stat(tomlPath); err == nil {
		existed = true
		if !opts.Force {
			return nil, fmt.Errorf("project %q already exists at %s (use --force to overwrite)", slug, projectDir)
		}
	}

	cwd := opts.Cwd
	if cwd == "" {
		cwd, _ = os.Getwd()
	}

	// Resolve all repo arguments before mutating disk.
	repos := make([]Repo, 0, len(opts.RepoArgs))
	seen := map[string]bool{}
	for _, rawArg := range opts.RepoArgs {
		nameOverride := ""
		arg := strings.TrimSpace(rawArg)
		if arg == "" {
			continue
		}
		if eq := strings.IndexByte(arg, '='); eq > 0 {
			nameOverride = strings.TrimSpace(arg[:eq])
			arg = strings.TrimSpace(arg[eq+1:])
		}
		repo, err := ResolveRepo(nil, arg, cwd)
		if err != nil {
			return nil, err
		}
		if nameOverride != "" {
			repo.Name = nameOverride
		}
		if seen[repo.Name] {
			continue
		}
		seen[repo.Name] = true
		repos = append(repos, repo)
	}
	sort.Slice(repos, func(i, j int) bool {
		return repos[i].Name < repos[j].Name
	})

	if err := os.MkdirAll(reposDir, 0o755); err != nil {
		return nil, fmt.Errorf("create project directory %s: %w", reposDir, err)
	}

	// Write project.toml
	tomlContent, err := renderProjectTOML(slug, agent, model, DefaultControllerTemplate, true, repos)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(tomlPath, tomlContent, 0o644); err != nil {
		return nil, fmt.Errorf("write %s: %w", tomlPath, err)
	}

	// Write CONTEXT.md (preserve if exists unless --force)
	if _, err := os.Stat(contextPath); os.IsNotExist(err) || opts.Force {
		ctxContent := renderContextMD(slug, repos)
		if err := os.WriteFile(contextPath, []byte(ctxContent), 0o644); err != nil {
			return nil, fmt.Errorf("write %s: %w", contextPath, err)
		}
	}

	// Write AGENTS.md (First Mate controller rules)
	if _, err := os.Stat(agentsPath); os.IsNotExist(err) || opts.Force {
		if err := writeAgentsMD(agentsPath); err != nil {
			return nil, err
		}
	}

	// Create repos/<name> symlinks
	for _, r := range repos {
		linkPath := filepath.Join(reposDir, r.Name)
		if _, err := os.Lstat(linkPath); err == nil {
			if err := os.Remove(linkPath); err != nil {
				return nil, fmt.Errorf("replace symlink %s: %w", linkPath, err)
			}
		}
		if err := os.Symlink(r.Path, linkPath); err != nil {
			return nil, fmt.Errorf("symlink %s -> %s: %w", linkPath, r.Path, err)
		}
	}

	return &InitResult{
		Slug:               slug,
		Name:               slug,
		Dir:                RealPath(projectDir),
		ProjectTOML:        RealPath(tomlPath),
		ContextMD:          RealPath(contextPath),
		AgentsMD:           RealPath(agentsPath),
		DefaultAgent:       agent,
		DefaultModel:       model,
		ControllerTemplate: DefaultControllerTemplate,
		ShowWorktreeSpaces: true,
		Repos:              repos,
		Created:            !existed,
	}, nil
}

// EnsureAgentsMD ensures <projectDir>/AGENTS.md exists using the embedded First Mate rules.
func EnsureAgentsMD(projectDir string) (bool, error) {
	agentsPath := filepath.Join(projectDir, "AGENTS.md")
	if _, err := os.Stat(agentsPath); err == nil {
		return false, nil
	} else if !os.IsNotExist(err) {
		return false, fmt.Errorf("stat %s: %w", agentsPath, err)
	}
	if err := writeAgentsMD(agentsPath); err != nil {
		return false, err
	}
	return true, nil
}

func writeAgentsMD(agentsPath string) error {
	body, err := assets.TemplateBody("first-mate")
	if err != nil {
		return err
	}
	content := "# First Mate Controller Rules\n\n" + body + "\n"
	if err := os.WriteFile(agentsPath, []byte(content), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", agentsPath, err)
	}
	return nil
}

func renderProjectTOML(slug, defaultAgent, defaultModel, controllerTemplate string, showSpaces bool, repos []Repo) ([]byte, error) {
	var buf bytes.Buffer
	type projectSection struct {
		Name               string `toml:"name"`
		ShowWorktreeSpaces bool   `toml:"show_worktree_spaces"`
		DefaultAgent       string `toml:"default_agent"`
		DefaultModel       string `toml:"default_model,omitempty"`
		ControllerTemplate string `toml:"controller_template"`
	}
	type tomlDoc struct {
		Project projectSection    `toml:"project"`
		Repos   map[string]string `toml:"repos,omitempty"`
	}
	repoMap := make(map[string]string, len(repos))
	for _, r := range repos {
		repoMap[r.Name] = r.Path
	}
	doc := tomlDoc{
		Project: projectSection{
			Name:               slug,
			ShowWorktreeSpaces: showSpaces,
			DefaultAgent:       defaultAgent,
			DefaultModel:       defaultModel,
			ControllerTemplate: controllerTemplate,
		},
		Repos: repoMap,
	}
	if err := toml.NewEncoder(&buf).Encode(doc); err != nil {
		return nil, fmt.Errorf("encode project.toml: %w", err)
	}
	return buf.Bytes(), nil
}

func renderContextMD(slug string, repos []Repo) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", slug)
	b.WriteString("## Overview\n\n")
	b.WriteString("Describe the project goals, cross-repo contracts, and shared conventions here.\n\n")
	b.WriteString("## Repositories\n\n")
	if len(repos) == 0 {
		b.WriteString("- _(none configured yet)_\n")
	} else {
		for _, r := range repos {
			fmt.Fprintf(&b, "- `%s`: `%s`\n", r.Name, r.Path)
		}
	}
	return b.String()
}
