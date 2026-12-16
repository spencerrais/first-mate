package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spencerrais/first-mate/internal/gitwt"
	"github.com/spencerrais/first-mate/internal/herdr"
	"github.com/spencerrais/first-mate/internal/project"
)

// SyncWorktreeResult describes the sync outcome for a single discovered worktree.
type SyncWorktreeResult struct {
	Repo             string   `json:"repo"`
	Worktree         string   `json:"worktree"`
	Branch           string   `json:"branch,omitempty"`
	Path             string   `json:"path"`
	SpaceName        string   `json:"space_name"`
	SpaceID          string   `json:"space_id,omitempty"`
	Argv             []string `json:"argv,omitempty"`
	OpenChangesPanel bool     `json:"open_changes_panel"`
	Status           string   `json:"status"` // "opened", "would_open", "skipped"
	Reason           string   `json:"reason,omitempty"`
}

// SyncReport is the JSON payload emitted by `fm sync --json`.
type SyncReport struct {
	DryRun       bool                 `json:"dry_run"`
	HerdrRunning bool                 `json:"herdr_running"`
	Project      string               `json:"project,omitempty"`
	Opened       int                  `json:"opened"`
	WouldOpen    int                  `json:"would_open"`
	Skipped      int                  `json:"skipped"`
	Worktrees    []SyncWorktreeResult `json:"worktrees"`
	Warnings     []string             `json:"warnings,omitempty"`
}

type discoveredWorktree struct {
	repoName         string
	wtName           string
	branch           string
	path             string
	spaceName        string
	argv             []string
	openChangesPanel bool
}

// fm sync [--project <p>] [--no-focus] [--dry-run] [--json]
func (a *App) runSync(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	fs.SetOutput(a.stderr())
	projectArg := fs.String("project", "", "sync worktrees only for repos in this project")
	noFocus := fs.Bool("no-focus", false, "pass --focus false when opening new Herdr spaces")
	dryRun := fs.Bool("dry-run", false, "report planned openings without mutating Herdr")
	asJSON := fs.Bool("json", false, "output JSON")

	if _, err := parseInterspersed(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	report := SyncReport{
		DryRun:       *dryRun,
		HerdrRunning: true,
		Worktrees:    make([]SyncWorktreeResult, 0),
	}

	// 1. Discover candidate repositories (deduped by realpath).
	repos, projSlug, err := discoverSyncRepos(*projectArg, a.cwd())
	if err != nil {
		return err
	}
	report.Project = projSlug

	// 2. When not --dry-run, check `herdr-app status` and exit 0 cleanly if Herdr is not running.
	hcHerdr := a.herdrClient()
	if !*dryRun {
		if err := hcHerdr.Status(ctx); err != nil {
			report.HerdrRunning = false
			if *asJSON {
				return a.writeJSON(report)
			}
			fmt.Fprintln(a.stdout(), "herdr-app is not running; skipping sync")
			return nil
		}
	}

	// 3. List open local spaces via `herdr-app ls`.
	openByFolder := map[string]herdr.Space{}
	spaces, lsErr := hcHerdr.ListSpaces(ctx)
	if lsErr != nil {
		if !*dryRun {
			return lsErr
		}
		report.HerdrRunning = false
	} else {
		for _, sp := range spaces {
			if sp.Machine != nil && strings.TrimSpace(*sp.Machine) != "" {
				continue
			}
			if sp.Folder == "" {
				continue
			}
			openByFolder[project.RealPath(sp.Folder)] = sp
		}
	}

	// 4. Discover worktrees via `git worktree list --porcelain` across repos (deduped by realpath).
	worktrees, warnings := discoverSyncWorktrees(ctx, repos)
	report.Warnings = warnings

	// 5. Open missing spaces or preview in --dry-run.
	for _, wt := range worktrees {
		res := SyncWorktreeResult{
			Repo:             wt.repoName,
			Worktree:         wt.wtName,
			Branch:           wt.branch,
			Path:             wt.path,
			SpaceName:        wt.spaceName,
			Argv:             wt.argv,
			OpenChangesPanel: wt.openChangesPanel,
		}

		if existing, ok := openByFolder[wt.path]; ok {
			res.Status = "skipped"
			res.Reason = "already_open"
			res.SpaceID = existing.ID
			report.Skipped++
			report.Worktrees = append(report.Worktrees, res)
			continue
		}

		if *dryRun {
			res.Status = "would_open"
			report.WouldOpen++
			report.Worktrees = append(report.Worktrees, res)
			continue
		}

		if err := hcHerdr.OpenSpace(ctx, herdr.OpenSpaceOptions{
			Name:             wt.spaceName,
			Folder:           wt.path,
			Argv:             wt.argv,
			NoFocus:          *noFocus,
			OpenChangesPanel: wt.openChangesPanel,
		}); err != nil {
			return fmt.Errorf("open space %q (%s): %w", wt.spaceName, wt.path, err)
		}

		res.Status = "opened"
		report.Opened++
		openByFolder[wt.path] = herdr.Space{Name: wt.spaceName, Folder: wt.path}
		report.Worktrees = append(report.Worktrees, res)
	}

	if *asJSON {
		return a.writeJSON(report)
	}

	if *dryRun {
		fmt.Fprintf(a.stdout(), "fm sync (dry-run): %d to open, %d already open\n", report.WouldOpen, report.Skipped)
		for _, w := range report.Worktrees {
			if w.Status == "would_open" {
				fmt.Fprintf(a.stdout(), "  + %s (%s)\n", w.SpaceName, w.Path)
			}
		}
	} else {
		fmt.Fprintf(a.stdout(), "fm sync: opened %d, skipped %d\n", report.Opened, report.Skipped)
		for _, w := range report.Worktrees {
			if w.Status == "opened" {
				fmt.Fprintf(a.stdout(), "  + %s (%s)\n", w.SpaceName, w.Path)
			}
		}
	}
	return nil
}

func discoverSyncRepos(projectArg, cwd string) ([]project.Repo, string, error) {
	if strings.TrimSpace(projectArg) != "" {
		proj, err := project.Resolve(projectArg, cwd)
		if err != nil {
			return nil, "", err
		}
		seen := map[string]bool{}
		out := make([]project.Repo, 0, len(proj.Repos))
		for _, r := range proj.Repos {
			rp := project.RealPath(r.Path)
			if rp == "" || seen[rp] {
				continue
			}
			seen[rp] = true
			out = append(out, project.Repo{Name: r.Name, Path: rp})
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].Name != out[j].Name {
				return out[i].Name < out[j].Name
			}
			return out[i].Path < out[j].Path
		})
		return out, proj.Slug, nil
	}

	byPath := map[string]project.Repo{}

	// Source A: all dirs under UTREE_WORK_DIR (or ~/Work) containing .utree/
	if workDir, err := project.WorkDir(); err == nil {
		if entries, err := os.ReadDir(workDir); err == nil {
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), ".") {
					continue
				}
				full := filepath.Join(workDir, entry.Name())
				st, err := os.Stat(full)
				if err != nil || !st.IsDir() {
					continue
				}
				utreeDir := filepath.Join(full, ".utree")
				if ust, err := os.Stat(utreeDir); err == nil && ust.IsDir() {
					rp := project.RealPath(full)
					byPath[rp] = project.Repo{Name: entry.Name(), Path: rp}
				}
			}
		}
	}

	// Source B: all repos across ~/Work/projects/*/project.toml (and FIRST_MATE_PROJECTS_DIR)
	if plist, err := project.List(); err == nil && plist != nil {
		for _, p := range plist.Projects {
			for _, r := range p.Repos {
				rp := project.RealPath(r.Path)
				if rp == "" {
					continue
				}
				if st, err := os.Stat(rp); err != nil || !st.IsDir() {
					continue
				}
				if _, exists := byPath[rp]; !exists {
					byPath[rp] = project.Repo{Name: r.Name, Path: rp}
				}
			}
		}
	}

	out := make([]project.Repo, 0, len(byPath))
	for _, r := range byPath {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Path < out[j].Path
	})
	return out, "", nil
}

func discoverSyncWorktrees(ctx context.Context, repos []project.Repo) ([]discoveredWorktree, []string) {
	seenWT := map[string]bool{}
	var out []discoveredWorktree
	var warnings []string

	for _, repo := range repos {
		info, err := gitwt.InspectRepo(ctx, repo.Path)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("skip repo %s (%s): %v", repo.Name, repo.Path, err))
			continue
		}
		entries, err := gitwt.ListWorktrees(ctx, info.AnchorDir)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("list worktrees %s: %v", repo.Name, err))
			continue
		}
		herdrCfg := gitwt.LoadHerdrConfig(info.RepoRoot)

		for _, entry := range entries {
			if entry.Bare {
				continue
			}
			wtReal := project.RealPath(entry.Path)
			if wtReal == "" || seenWT[wtReal] {
				continue
			}
			if st, err := os.Stat(wtReal); err != nil || !st.IsDir() {
				continue
			}
			seenWT[wtReal] = true

			wtName := deriveWorktreeName(info, repo.Name, wtReal, entry.Branch)
			isDefault := (entry.Branch != "" && entry.Branch == info.DefaultBranch) || wtName == info.DefaultBranch
			spaceName := gitwt.RenderSpaceName(herdrCfg.NameTemplate, repo.Name, wtName, entry.Branch, isDefault)

			out = append(out, discoveredWorktree{
				repoName:         repo.Name,
				wtName:           wtName,
				branch:           entry.Branch,
				path:             wtReal,
				spaceName:        spaceName,
				argv:             append([]string(nil), herdrCfg.Argv...),
				openChangesPanel: herdrCfg.OpenChangesPanel,
			})
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].repoName != out[j].repoName {
			return out[i].repoName < out[j].repoName
		}
		if out[i].wtName != out[j].wtName {
			return out[i].wtName < out[j].wtName
		}
		return out[i].path < out[j].path
	})
	return out, warnings
}

func deriveWorktreeName(info *gitwt.RepoInfo, repoName, wtReal, branch string) string {
	base := filepath.Base(wtReal)
	if info.Layout == gitwt.LayoutPlain {
		if wtReal == project.RealPath(info.RepoRoot) {
			if branch != "" {
				return branch
			}
			if info.DefaultBranch != "" {
				return info.DefaultBranch
			}
			return base
		}
		prefix := repoName + "--"
		if strings.HasPrefix(base, prefix) && len(base) > len(prefix) {
			return strings.TrimPrefix(base, prefix)
		}
	}
	return base
}
