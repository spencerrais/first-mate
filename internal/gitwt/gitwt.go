package gitwt

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

// Layout describes how a repository is structured on disk.
type Layout string

const (
	LayoutSibling Layout = "sibling"
	LayoutPlain   Layout = "plain"
	LayoutBare    Layout = "bare"
)

var (
	ErrWorktreeNotFound = errors.New("worktree not found")
	ErrWorktreeDirty    = errors.New("worktree has uncommitted changes")
	ErrPrimaryWorktree  = errors.New("cannot remove primary git worktree")
)

// RepoInfo captures the discovered git structure under a repo root.
type RepoInfo struct {
	RepoRoot            string
	AnchorDir           string
	Layout              Layout
	DefaultBranch       string
	DefaultWorktreePath string
}

// WorktreeEntry represents one entry from `git worktree list --porcelain`.
type WorktreeEntry struct {
	Path     string
	Head     string
	Branch   string
	Bare     bool
	Detached bool
}

// CreateOptions configures CreateWorktree.
type CreateOptions struct {
	RepoRoot string
	Worktree string
	Branch   string
	Base     string
}

// CreateResult describes a created or reused worktree.
type CreateResult struct {
	Path            string `json:"path"`
	Worktree        string `json:"worktree"`
	Branch          string `json:"branch"`
	DefaultBranch   string `json:"default_branch"`
	IsDefaultBranch bool   `json:"is_default_branch"`
	Created         bool   `json:"created"`
	ReusedBranch    bool   `json:"reused_branch"`
	EnvCopied       bool   `json:"env_copied"`
}

// RemoveOptions configures RemoveWorktree.
type RemoveOptions struct {
	RepoRoot     string
	Worktree     string
	DeleteBranch bool
	Force        bool
}

// RemoveResult describes the outcome of removing a worktree and optionally its local branch.
type RemoveResult struct {
	Path                string `json:"path"`
	Worktree            string `json:"worktree"`
	Branch              string `json:"branch,omitempty"`
	WorktreeRemoved     bool   `json:"worktree_removed"`
	BranchDeleted       bool   `json:"branch_deleted"`
	BranchDeletedForced bool   `json:"branch_deleted_forced"`
	BranchKeptReason    string `json:"branch_kept_reason,omitempty"`
}

type utreeConfig struct {
	DefaultBranch string `toml:"default_branch"`
	BaseBranch    string `toml:"base_branch"`
	Git           struct {
		DefaultBranch string `toml:"default_branch"`
	} `toml:"git"`
	Worktree struct {
		DefaultBranch string `toml:"default_branch"`
	} `toml:"worktree"`
	Herdr struct {
		Argv             []string `toml:"argv"`
		OpenChangesPanel *bool    `toml:"open_changes_panel"`
		NameTemplate     string   `toml:"name_template"`
	} `toml:"herdr"`
}

// HerdrConfig holds optional utree-compatible `[herdr]` settings loaded from
// ~/.config/utree/config.toml and overridden by <repo>/.utree/config.toml.
type HerdrConfig struct {
	Argv             []string
	OpenChangesPanel bool
	NameTemplate     string
}

// DefaultHerdrConfig returns default Herdr sync settings.
func DefaultHerdrConfig() HerdrConfig {
	return HerdrConfig{
		OpenChangesPanel: true,
		NameTemplate:     "auto",
	}
}

// LoadHerdrConfig loads optional global (~/.config/utree/config.toml or
// $XDG_CONFIG_HOME/utree/config.toml) and repo-local (<repo>/.utree/config.toml)
// `[herdr]` configuration, merging repo-local fields over global defaults.
func LoadHerdrConfig(repoRoot string) HerdrConfig {
	cfg := DefaultHerdrConfig()

	var paths []string
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		paths = append(paths, filepath.Join(xdg, "utree", "config.toml"))
	} else if home, err := os.UserHomeDir(); err == nil && home != "" {
		paths = append(paths, filepath.Join(home, ".config", "utree", "config.toml"))
	}
	if repoRoot != "" {
		paths = append(paths, filepath.Join(repoRoot, ".utree", "config.toml"))
	}

	for _, p := range paths {
		var raw utreeConfig
		if _, err := toml.DecodeFile(p, &raw); err != nil {
			continue
		}
		if raw.Herdr.Argv != nil {
			cfg.Argv = append([]string(nil), raw.Herdr.Argv...)
		}
		if raw.Herdr.OpenChangesPanel != nil {
			cfg.OpenChangesPanel = *raw.Herdr.OpenChangesPanel
		}
		if s := strings.TrimSpace(raw.Herdr.NameTemplate); s != "" {
			cfg.NameTemplate = s
		}
	}
	return cfg
}

// RenderSpaceName computes the Herdr space name for a worktree using template
// ("auto" or custom placeholders {repo}, {worktree}/{wt}, {branch}).
func RenderSpaceName(tmpl, repoName, wtName, branch string, isDefaultBranch bool) string {
	t := strings.TrimSpace(tmpl)
	if t == "" || strings.EqualFold(t, "auto") {
		if isDefaultBranch {
			return repoName + "--" + wtName
		}
		return wtName
	}
	if branch == "" {
		branch = wtName
	}
	replacer := strings.NewReplacer(
		"{{repo}}", repoName,
		"{repo}", repoName,
		"{{worktree}}", wtName,
		"{worktree}", wtName,
		"{{wt}}", wtName,
		"{wt}", wtName,
		"{{branch}}", branch,
		"{branch}", branch,
	)
	rendered := strings.TrimSpace(replacer.Replace(t))
	if rendered == "" {
		return wtName
	}
	return rendered
}

var strippedGitEnvVars = map[string]struct{}{
	"GIT_DIR":                          {},
	"GIT_WORK_TREE":                    {},
	"GIT_INDEX_FILE":                   {},
	"GIT_COMMON_DIR":                   {},
	"GIT_OBJECT_DIRECTORY":             {},
	"GIT_ALTERNATE_OBJECT_DIRECTORIES": {},
	"GIT_PREFIX":                       {},
}

// CleanGitEnv returns a copy of env with inherited Git repository-override
// variables stripped so subprocess `git -C <dir>` calls target <dir> rather
// than an outer hook or worktree repository. If env is nil, os.Environ() is used.
func CleanGitEnv(env []string) []string {
	if env == nil {
		env = os.Environ()
	}
	cleaned := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if _, strip := strippedGitEnvVars[key]; strip {
			continue
		}
		cleaned = append(cleaned, entry)
	}
	return cleaned
}

func runGit(ctx context.Context, dir string, args ...string) (string, string, error) {
	cmdArgs := make([]string, 0, len(args)+2)
	if dir != "" {
		cmdArgs = append(cmdArgs, "-C", dir)
	}
	cmdArgs = append(cmdArgs, args...)
	cmd := exec.CommandContext(ctx, "git", cmdArgs...)
	cmd.Env = CleanGitEnv(os.Environ())
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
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

func readUtreeDefaultBranch(dirs ...string) string {
	for _, d := range dirs {
		if d == "" {
			continue
		}
		cfgPath := filepath.Join(d, ".utree", "config.toml")
		var cfg utreeConfig
		if _, err := toml.DecodeFile(cfgPath, &cfg); err != nil {
			continue
		}
		for _, cand := range []string{
			cfg.DefaultBranch,
			cfg.Git.DefaultBranch,
			cfg.Worktree.DefaultBranch,
			cfg.BaseBranch,
		} {
			if s := strings.TrimSpace(cand); s != "" {
				return s
			}
		}
	}
	return ""
}

func isBareRepo(ctx context.Context, dir string) bool {
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(dir, "objects")); err != nil {
		return false
	}
	out, _, err := runGit(ctx, dir, "rev-parse", "--is-bare-repository")
	return err == nil && strings.TrimSpace(out) == "true"
}

// InspectRepo detects whether repoRoot is a sibling-worktree container, a bare repo,
// or a plain git repository, and resolves its default branch and default-branch worktree.
func InspectRepo(ctx context.Context, repoRoot string) (*RepoInfo, error) {
	root := realPath(repoRoot)
	infoStat, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("stat repo %s: %w", repoRoot, err)
	}
	if !infoStat.IsDir() {
		return nil, fmt.Errorf("repo path is not a directory: %s", repoRoot)
	}

	utreeDefault := readUtreeDefaultBranch(root)

	var layout Layout
	var anchorDir string

	// Case 1: <repo>/.git exists directly (plain repo or bare with .git)
	if _, err := os.Stat(filepath.Join(root, ".git")); err == nil {
		out, _, gitErr := runGit(ctx, root, "rev-parse", "--is-bare-repository")
		if gitErr == nil && strings.TrimSpace(out) == "true" {
			layout = LayoutBare
		} else {
			layout = LayoutPlain
		}
		anchorDir = root
	} else if isBareRepo(ctx, root) {
		// Case 2: <repo> itself is a bare repo
		layout = LayoutBare
		anchorDir = root
	} else if bareSub := filepath.Join(root, ".bare"); isBareRepo(ctx, bareSub) {
		// Case 3: <repo>/.bare container layout
		layout = LayoutSibling
		anchorDir = bareSub
	} else {
		// Case 4: sibling layout (<repo>/main, <repo>/master, or any <repo>/<child>/.git)
		found, err := findSiblingAnchor(root, utreeDefault)
		if err != nil {
			return nil, err
		}
		layout = LayoutSibling
		anchorDir = found
	}

	defaultBranch := detectDefaultBranch(ctx, root, anchorDir)

	var defaultWTPath string
	if wts, err := ListWorktrees(ctx, anchorDir); err == nil {
		for _, wt := range wts {
			if wt.Bare {
				continue
			}
			if wt.Branch == defaultBranch {
				defaultWTPath = wt.Path
				break
			}
		}
	}
	if defaultWTPath == "" {
		switch layout {
		case LayoutSibling:
			cand := filepath.Join(root, defaultBranch)
			if st, err := os.Stat(cand); err == nil && st.IsDir() {
				defaultWTPath = realPath(cand)
			} else if _, err := os.Stat(filepath.Join(anchorDir, ".git")); err == nil {
				defaultWTPath = anchorDir
			}
		case LayoutPlain:
			defaultWTPath = root
		}
	}

	return &RepoInfo{
		RepoRoot:            root,
		AnchorDir:           anchorDir,
		Layout:              layout,
		DefaultBranch:       defaultBranch,
		DefaultWorktreePath: defaultWTPath,
	}, nil
}

func findSiblingAnchor(root, preferred string) (string, error) {
	candidates := make([]string, 0, 3)
	if preferred != "" {
		candidates = append(candidates, preferred)
	}
	candidates = append(candidates, "main", "master")

	for _, name := range candidates {
		dir := filepath.Join(root, name)
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return realPath(dir), nil
		}
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		return "", fmt.Errorf("read repo directory %s: %w", root, err)
	}

	var fallback string
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		st, err := os.Lstat(filepath.Join(dir, ".git"))
		if err != nil {
			continue
		}
		// Prefer primary checkout where .git is a directory.
		if st.IsDir() {
			return realPath(dir), nil
		}
		if fallback == "" {
			fallback = realPath(dir)
		}
	}

	if fallback != "" {
		return fallback, nil
	}
	return "", fmt.Errorf("no git repository found under %s", root)
}

func detectDefaultBranch(ctx context.Context, repoRoot, anchorDir string) string {
	// 1. Optional .utree/config.toml
	if b := readUtreeDefaultBranch(repoRoot, anchorDir); b != "" {
		return b
	}
	// 2. origin/HEAD
	if out, _, err := runGit(ctx, anchorDir, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil {
		s := strings.TrimSpace(out)
		s = strings.TrimPrefix(s, "origin/")
		if s != "" {
			return s
		}
	}
	// 3. local main
	if _, _, err := runGit(ctx, anchorDir, "show-ref", "--verify", "--quiet", "refs/heads/main"); err == nil {
		return "main"
	}
	// 4. local master
	if _, _, err := runGit(ctx, anchorDir, "show-ref", "--verify", "--quiet", "refs/heads/master"); err == nil {
		return "master"
	}
	// 5. Fallback to current branch at anchorDir
	if out, _, err := runGit(ctx, anchorDir, "symbolic-ref", "--quiet", "--short", "HEAD"); err == nil {
		if s := strings.TrimSpace(out); s != "" {
			return s
		}
	}
	return "main"
}

// ListWorktrees parses `git worktree list --porcelain`.
func ListWorktrees(ctx context.Context, anchorDir string) ([]WorktreeEntry, error) {
	out, stderr, err := runGit(ctx, anchorDir, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("git worktree list failed: %w (%s)", err, strings.TrimSpace(stderr))
	}

	var entries []WorktreeEntry
	var cur *WorktreeEntry
	flush := func() {
		if cur != nil && cur.Path != "" {
			entries = append(entries, *cur)
		}
		cur = nil
	}

	for _, rawLine := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			flush()
			continue
		}
		if strings.HasPrefix(line, "worktree ") {
			flush()
			p := strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
			cur = &WorktreeEntry{Path: realPath(p)}
			continue
		}
		if cur == nil {
			continue
		}
		switch {
		case strings.HasPrefix(line, "HEAD "):
			cur.Head = strings.TrimSpace(strings.TrimPrefix(line, "HEAD "))
		case strings.HasPrefix(line, "branch "):
			ref := strings.TrimSpace(strings.TrimPrefix(line, "branch "))
			cur.Branch = strings.TrimPrefix(ref, "refs/heads/")
		case line == "bare":
			cur.Bare = true
		case line == "detached":
			cur.Detached = true
		}
	}
	flush()
	return entries, nil
}

func validateWorktreeName(name string) error {
	n := strings.TrimSpace(name)
	if n == "" || n == "." || n == ".." || strings.ContainsAny(n, `/\`) {
		return fmt.Errorf("invalid worktree name %q", name)
	}
	return nil
}

func computeTargetPath(info *RepoInfo, worktree, branch string) string {
	switch info.Layout {
	case LayoutPlain:
		if worktree == info.DefaultBranch && branch == info.DefaultBranch {
			return info.RepoRoot
		}
		return filepath.Join(filepath.Dir(info.RepoRoot), filepath.Base(info.RepoRoot)+"--"+worktree)
	default:
		return filepath.Join(info.RepoRoot, worktree)
	}
}

func localBranchExists(ctx context.Context, anchorDir, branch string) bool {
	_, _, err := runGit(ctx, anchorDir, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	return err == nil
}

func refExists(ctx context.Context, anchorDir, ref string) bool {
	_, _, err := runGit(ctx, anchorDir, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	return err == nil
}

// CreateWorktree creates (or reuses) a sibling git worktree and copies .env from
// the default-branch worktree when present.
func CreateWorktree(ctx context.Context, opts CreateOptions) (*CreateResult, error) {
	if err := validateWorktreeName(opts.Worktree); err != nil {
		return nil, err
	}
	info, err := InspectRepo(ctx, opts.RepoRoot)
	if err != nil {
		return nil, err
	}

	branch := strings.TrimSpace(opts.Branch)
	if branch == "" {
		branch = opts.Worktree
	}
	targetPath := computeTargetPath(info, opts.Worktree, branch)
	targetReal := realPath(targetPath)

	existing, err := ListWorktrees(ctx, info.AnchorDir)
	if err != nil {
		return nil, err
	}

	isDefault := opts.Worktree == info.DefaultBranch || branch == info.DefaultBranch

	for _, wt := range existing {
		if wt.Bare {
			continue
		}
		if realPath(wt.Path) == targetReal {
			actualBranch := wt.Branch
			if actualBranch == "" {
				actualBranch = branch
			}
			envCopied, err := copyEnvIfPresent(info.DefaultWorktreePath, targetReal)
			if err != nil {
				return nil, err
			}
			return &CreateResult{
				Path:            targetReal,
				Worktree:        opts.Worktree,
				Branch:          actualBranch,
				DefaultBranch:   info.DefaultBranch,
				IsDefaultBranch: isDefault,
				Created:         false,
				ReusedBranch:    true,
				EnvCopied:       envCopied,
			}, nil
		}
		if wt.Branch != "" && wt.Branch == branch {
			return nil, fmt.Errorf("branch %q is already checked out at %s", branch, wt.Path)
		}
	}

	if _, err := os.Stat(targetPath); err == nil {
		return nil, fmt.Errorf("target path %s already exists and is not a git worktree", targetPath)
	}

	reusedBranch := false
	if localBranchExists(ctx, info.AnchorDir, branch) {
		reusedBranch = true
		if _, stderr, err := runGit(ctx, info.AnchorDir, "worktree", "add", targetPath, branch); err != nil {
			return nil, fmt.Errorf("git worktree add %s %s: %w (%s)", targetPath, branch, err, strings.TrimSpace(stderr))
		}
	} else {
		baseRef := strings.TrimSpace(opts.Base)
		if baseRef == "" {
			switch {
			case localBranchExists(ctx, info.AnchorDir, info.DefaultBranch):
				baseRef = info.DefaultBranch
			case refExists(ctx, info.AnchorDir, "refs/remotes/origin/"+info.DefaultBranch):
				baseRef = "origin/" + info.DefaultBranch
			default:
				baseRef = "HEAD"
			}
		}
		if _, stderr, err := runGit(ctx, info.AnchorDir, "worktree", "add", "-b", branch, targetPath, baseRef); err != nil {
			return nil, fmt.Errorf("git worktree add -b %s %s %s: %w (%s)", branch, targetPath, baseRef, err, strings.TrimSpace(stderr))
		}
	}

	createdReal := realPath(targetPath)
	envCopied, err := copyEnvIfPresent(info.DefaultWorktreePath, createdReal)
	if err != nil {
		return nil, err
	}

	return &CreateResult{
		Path:            createdReal,
		Worktree:        opts.Worktree,
		Branch:          branch,
		DefaultBranch:   info.DefaultBranch,
		IsDefaultBranch: isDefault,
		Created:         true,
		ReusedBranch:    reusedBranch,
		EnvCopied:       envCopied,
	}, nil
}

func copyEnvIfPresent(defaultWorktreePath, targetPath string) (bool, error) {
	if defaultWorktreePath == "" || targetPath == "" {
		return false, nil
	}
	if realPath(defaultWorktreePath) == realPath(targetPath) {
		return false, nil
	}
	src := filepath.Join(defaultWorktreePath, ".env")
	st, err := os.Stat(src)
	if err != nil || st.IsDir() {
		return false, nil
	}
	dst := filepath.Join(targetPath, ".env")
	if _, err := os.Stat(dst); err == nil {
		// Never overwrite an existing .env in target worktree.
		return false, nil
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return false, fmt.Errorf("read %s: %w", src, err)
	}
	mode := st.Mode().Perm()
	if mode == 0 {
		mode = 0o600
	}
	if err := os.WriteFile(dst, data, mode); err != nil {
		return false, fmt.Errorf("write %s: %w", dst, err)
	}
	return true, nil
}

// FindWorktree locates an existing worktree under repoRoot by worktree name.
func FindWorktree(ctx context.Context, repoRoot, worktree string) (*RepoInfo, *WorktreeEntry, error) {
	if err := validateWorktreeName(worktree); err != nil {
		return nil, nil, err
	}
	info, err := InspectRepo(ctx, repoRoot)
	if err != nil {
		return nil, nil, err
	}
	entries, err := ListWorktrees(ctx, info.AnchorDir)
	if err != nil {
		return nil, nil, err
	}

	candidates := []string{
		realPath(filepath.Join(info.RepoRoot, worktree)),
		realPath(filepath.Join(filepath.Dir(info.RepoRoot), filepath.Base(info.RepoRoot)+"--"+worktree)),
	}
	for _, cand := range candidates {
		for i := range entries {
			if entries[i].Bare {
				continue
			}
			if realPath(entries[i].Path) == cand {
				return info, &entries[i], nil
			}
		}
	}

	for i := range entries {
		if entries[i].Bare {
			continue
		}
		if filepath.Base(entries[i].Path) == worktree || entries[i].Branch == worktree {
			return info, &entries[i], nil
		}
	}

	return info, nil, fmt.Errorf("%w: %s in %s", ErrWorktreeNotFound, worktree, info.RepoRoot)
}

// IsPrimaryWorktree reports whether wtPath owns the primary .git directory (not a linked worktree).
func IsPrimaryWorktree(wtPath string) bool {
	st, err := os.Lstat(filepath.Join(wtPath, ".git"))
	if err != nil {
		return false
	}
	return st.IsDir()
}

// IsDirty checks whether a worktree has uncommitted changes via `git status --porcelain`.
func IsDirty(ctx context.Context, wtPath string) (bool, string, error) {
	out, stderr, err := runGit(ctx, wtPath, "status", "--porcelain")
	if err != nil {
		return false, "", fmt.Errorf("git status --porcelain in %s: %w (%s)", wtPath, err, strings.TrimSpace(stderr))
	}
	trimmed := strings.TrimSpace(out)
	return trimmed != "", trimmed, nil
}

// CheckRemovable validates that a worktree exists, is not primary, and is clean (unless force).
func CheckRemovable(ctx context.Context, repoRoot, worktree string, force bool) (*RepoInfo, *WorktreeEntry, error) {
	info, wt, err := FindWorktree(ctx, repoRoot, worktree)
	if err != nil {
		return nil, nil, err
	}
	if IsPrimaryWorktree(wt.Path) {
		return info, wt, fmt.Errorf("%w: %s", ErrPrimaryWorktree, wt.Path)
	}
	if !force {
		dirty, statusOut, err := IsDirty(ctx, wt.Path)
		if err != nil {
			return info, wt, err
		}
		if dirty {
			return info, wt, fmt.Errorf("%w in %s (use --force to override):\n%s", ErrWorktreeDirty, wt.Path, statusOut)
		}
	}
	return info, wt, nil
}

// RemoveWorktree removes a git worktree and cleans up its local branch when merged
// (or forcefully with DeleteBranch). It never deletes remote branches.
func RemoveWorktree(ctx context.Context, opts RemoveOptions) (*RemoveResult, error) {
	info, wt, err := CheckRemovable(ctx, opts.RepoRoot, opts.Worktree, opts.Force)
	if err != nil {
		return nil, err
	}

	branch := wt.Branch
	if branch == "" {
		if out, _, err := runGit(ctx, wt.Path, "symbolic-ref", "--quiet", "--short", "HEAD"); err == nil {
			branch = strings.TrimSpace(out)
		}
	}

	removeArgs := []string{"worktree", "remove"}
	if opts.Force {
		removeArgs = append(removeArgs, "--force")
	}
	removeArgs = append(removeArgs, wt.Path)
	if _, stderr, err := runGit(ctx, info.AnchorDir, removeArgs...); err != nil {
		return nil, fmt.Errorf("git worktree remove %s: %w (%s)", wt.Path, err, strings.TrimSpace(stderr))
	}

	res := &RemoveResult{
		Path:            wt.Path,
		Worktree:        opts.Worktree,
		Branch:          branch,
		WorktreeRemoved: true,
	}

	// Local branch cleanup only — never delete remote branches or the default branch.
	if branch != "" && branch != info.DefaultBranch && localBranchExists(ctx, info.AnchorDir, branch) {
		if opts.DeleteBranch {
			if _, stderr, err := runGit(ctx, info.AnchorDir, "branch", "-D", branch); err != nil {
				return res, fmt.Errorf("git branch -D %s: %w (%s)", branch, err, strings.TrimSpace(stderr))
			}
			res.BranchDeleted = true
			res.BranchDeletedForced = true
		} else {
			defaultRef := ""
			switch {
			case localBranchExists(ctx, info.AnchorDir, info.DefaultBranch):
				defaultRef = "refs/heads/" + info.DefaultBranch
			case refExists(ctx, info.AnchorDir, "refs/remotes/origin/"+info.DefaultBranch):
				defaultRef = "refs/remotes/origin/" + info.DefaultBranch
			}
			if defaultRef != "" {
				if _, _, err := runGit(ctx, info.AnchorDir, "merge-base", "--is-ancestor", "refs/heads/"+branch, defaultRef); err == nil {
					if _, stderr, delErr := runGit(ctx, info.AnchorDir, "branch", "-d", branch); delErr != nil {
						return res, fmt.Errorf("git branch -d %s: %w (%s)", branch, delErr, strings.TrimSpace(stderr))
					}
					res.BranchDeleted = true
				} else {
					res.BranchKeptReason = "unmerged"
				}
			} else {
				res.BranchKeptReason = "default_branch_unresolved"
			}
		}
	}

	return res, nil
}
