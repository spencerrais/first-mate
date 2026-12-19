package project

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectsDirPrecedence(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("FIRST_MATE_PROJECTS_DIR", "")
	t.Setenv("UTREE_WORK_DIR", "")

	got, err := ProjectsDir()
	if err != nil {
		t.Fatalf("ProjectsDir default: %v", err)
	}
	want := filepath.Join(home, "Work", "projects")
	if got != want {
		t.Errorf("default ProjectsDir = %q, want %q", got, want)
	}

	customWork := filepath.Join(home, "CustomWork")
	t.Setenv("UTREE_WORK_DIR", customWork)
	got, err = ProjectsDir()
	if err != nil {
		t.Fatalf("ProjectsDir UTREE_WORK_DIR: %v", err)
	}
	if got != filepath.Join(customWork, "projects") {
		t.Errorf("UTREE_WORK_DIR ProjectsDir = %q, want %q", got, filepath.Join(customWork, "projects"))
	}

	customProjects := filepath.Join(home, "MyProjects")
	t.Setenv("FIRST_MATE_PROJECTS_DIR", customProjects)
	got, err = ProjectsDir()
	if err != nil {
		t.Fatalf("ProjectsDir FIRST_MATE_PROJECTS_DIR: %v", err)
	}
	if got != customProjects {
		t.Errorf("FIRST_MATE_PROJECTS_DIR ProjectsDir = %q, want %q", got, customProjects)
	}
}

func TestInitListAndResolve(t *testing.T) {
	home := t.TempDir()
	workDir := filepath.Join(home, "Work")
	projectsDir := filepath.Join(workDir, "projects")
	t.Setenv("HOME", home)
	t.Setenv("UTREE_WORK_DIR", workDir)
	t.Setenv("FIRST_MATE_PROJECTS_DIR", projectsDir)

	repoA := filepath.Join(workDir, "alpha")
	repoB := filepath.Join(home, "elsewhere", "beta")
	if err := os.MkdirAll(repoA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(repoB, 0o755); err != nil {
		t.Fatal(err)
	}

	res, err := Init(InitOptions{
		Slug:         "demo-lab",
		RepoArgs:     []string{"alpha", repoB},
		DefaultAgent: "codex",
	})
	if err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	if !res.Created {
		t.Errorf("expected Created=true")
	}
	if res.DefaultAgent != "codex" {
		t.Errorf("DefaultAgent = %q, want codex", res.DefaultAgent)
	}
	if len(res.Repos) != 2 {
		t.Fatalf("expected 2 repos, got %d", len(res.Repos))
	}

	// Verify scaffolded files and symlinks.
	for _, f := range []string{"project.toml", "CONTEXT.md", "AGENTS.md"} {
		p := filepath.Join(res.Dir, f)
		data, err := os.ReadFile(p)
		if err != nil || len(data) == 0 {
			t.Errorf("expected non-empty %s: err=%v", p, err)
		}
	}
	agentsData, _ := os.ReadFile(filepath.Join(res.Dir, "AGENTS.md"))
	if !strings.Contains(string(agentsData), "First Mate") {
		t.Errorf("AGENTS.md missing First Mate controller rules")
	}
	if !strings.Contains(string(agentsData), "Delegate all code/file edits and agent-driven reviews inside member repos to visible workers") {
		t.Errorf("AGENTS.md missing delegation rule")
	}
	if !strings.Contains(string(agentsData), "codex exec") || !strings.Contains(string(agentsData), "pi -p") {
		t.Errorf("AGENTS.md missing prohibition on headless background CLIs")
	}
	if !strings.Contains(string(agentsData), "pi --list-models") {
		t.Errorf("AGENTS.md missing pi --list-models guidance")
	}
	if !strings.Contains(string(agentsData), "Use feature branches and pull requests") || !strings.Contains(string(agentsData), "gh pr create") {
		t.Errorf("AGENTS.md missing PR-workflow rule")
	}
	for _, name := range []string{"alpha", "beta"} {
		link := filepath.Join(res.Dir, "repos", name)
		fi, err := os.Lstat(link)
		if err != nil {
			t.Fatalf("missing repo symlink %s: %v", link, err)
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			t.Errorf("expected %s to be a symlink", link)
		}
	}

	// Re-init without --force fails.
	if _, err := Init(InitOptions{Slug: "demo-lab"}); err == nil {
		t.Errorf("expected error when re-initializing existing project without --force")
	}

	// Re-init with --force and pi + default_model succeeds and round-trips through Load.
	piRes, err := Init(InitOptions{
		Slug:         "demo-lab",
		RepoArgs:     []string{"alpha"},
		DefaultAgent: "pi",
		DefaultModel: "local-glimmer/muse-glimmer-1.5-30b",
		Force:        true,
	})
	if err != nil {
		t.Fatalf("Init --force with pi failed: %v", err)
	}
	if piRes.DefaultAgent != "pi" || piRes.DefaultModel != "local-glimmer/muse-glimmer-1.5-30b" {
		t.Errorf("unexpected InitResult agent/model: %+v", piRes)
	}
	loadedPi, err := Load(piRes.Dir)
	if err != nil {
		t.Fatalf("Load pi project failed: %v", err)
	}
	if loadedPi.DefaultAgent != "pi" || loadedPi.DefaultModel != "local-glimmer/muse-glimmer-1.5-30b" {
		t.Errorf("loaded pi project agent/model = %q/%q, want pi/local-glimmer/muse-glimmer-1.5-30b", loadedPi.DefaultAgent, loadedPi.DefaultModel)
	}

	// Re-init with --force back to agy succeeds and omits default_model.
	if _, err := Init(InitOptions{Slug: "demo-lab", RepoArgs: []string{"alpha"}, DefaultAgent: "agy", Force: true}); err != nil {
		t.Fatalf("Init --force failed: %v", err)
	}

	// Verify List JSON schema matches first-mates Herdr sidebar mod contract.
	list, err := List()
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	rawJSON, err := json.Marshal(list)
	if err != nil {
		t.Fatalf("marshal ProjectsList: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatalf("unmarshal ProjectsList: %v", err)
	}
	if decoded["projects_dir"] != projectsDir {
		t.Errorf("projects_dir = %v, want %q", decoded["projects_dir"], projectsDir)
	}
	projectsArr, ok := decoded["projects"].([]any)
	if !ok || len(projectsArr) != 1 {
		t.Fatalf("expected 1 project in JSON, got %v", decoded["projects"])
	}
	pObj := projectsArr[0].(map[string]any)
	for _, key := range []string{"slug", "name", "dir", "show_worktree_spaces", "default_agent", "repos"} {
		if _, exists := pObj[key]; !exists {
			t.Errorf("missing required JSON key %q in project: %v", key, pObj)
		}
	}

	// Resolve from nested subdirectory inside project dir.
	nested := filepath.Join(res.Dir, "notes", "sub")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	resolved, err := Resolve("", nested)
	if err != nil {
		t.Fatalf("Resolve from nested dir failed: %v", err)
	}
	if resolved.Slug != "demo-lab" {
		t.Errorf("resolved slug = %q, want demo-lab", resolved.Slug)
	}

	// EnsureAgentsMD creates missing AGENTS.md.
	agentsPath := filepath.Join(res.Dir, "AGENTS.md")
	_ = os.Remove(agentsPath)
	created, err := EnsureAgentsMD(res.Dir)
	if err != nil || !created {
		t.Fatalf("EnsureAgentsMD expected created=true, err=nil; got created=%v err=%v", created, err)
	}
	createdAgain, err := EnsureAgentsMD(res.Dir)
	if err != nil || createdAgain {
		t.Fatalf("second EnsureAgentsMD expected created=false, err=nil; got created=%v err=%v", createdAgain, err)
	}

	// Verify rendered project.toml uses canonical [project] and [repos] tables.
	tomlBytes, err := os.ReadFile(filepath.Join(res.Dir, "project.toml"))
	if err != nil {
		t.Fatalf("read project.toml: %v", err)
	}
	tomlStr := string(tomlBytes)
	if !strings.Contains(tomlStr, "[project]") || !strings.Contains(tomlStr, "[repos]") {
		t.Errorf("expected canonical [project] and [repos] tables in project.toml:\n%s", tomlStr)
	}
}

func TestLoadProjectTableAndTopLevelFallback(t *testing.T) {
	home := t.TempDir()
	workDir := filepath.Join(home, "Work")
	projectsDir := filepath.Join(workDir, "projects")
	t.Setenv("HOME", home)
	t.Setenv("UTREE_WORK_DIR", workDir)
	t.Setenv("FIRST_MATE_PROJECTS_DIR", projectsDir)

	repoDir := filepath.Join(workDir, "first-mate")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Canonical [project] table with name != slug and show_worktree_spaces = false.
	projDir := filepath.Join(projectsDir, "first-mate-lab")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	canonicalTOML := `
[project]
name = "devxp"
show_worktree_spaces = false
default_agent = "codex"
controller_template = "custom-ctrl"

[repos]
first-mate = "` + repoDir + `"
`
	if err := os.WriteFile(filepath.Join(projDir, "project.toml"), []byte(canonicalTOML), 0o644); err != nil {
		t.Fatal(err)
	}

	p, err := Load(projDir)
	if err != nil {
		t.Fatalf("Load canonical [project] failed: %v", err)
	}
	if p.Slug != "first-mate-lab" || p.Name != "devxp" {
		t.Errorf("expected slug=first-mate-lab name=devxp, got slug=%q name=%q", p.Slug, p.Name)
	}
	if p.ShowWorktreeSpaces {
		t.Errorf("expected ShowWorktreeSpaces=false")
	}
	if p.DefaultAgent != "codex" || p.ControllerTemplate != "custom-ctrl" {
		t.Errorf("unexpected agent/template: %+v", p)
	}
	if len(p.Repos) != 1 || p.Repos[0].Name != "first-mate" || p.Repos[0].Path != RealPath(repoDir) {
		t.Errorf("unexpected repos: %+v", p.Repos)
	}

	// Verify List() JSON emits name != slug and show_worktree_spaces = false.
	list, err := List()
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	rawJSON, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	var decoded ProjectsList
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Projects) != 1 || decoded.Projects[0].Slug != "first-mate-lab" || decoded.Projects[0].Name != "devxp" || decoded.Projects[0].ShowWorktreeSpaces {
		t.Errorf("unexpected ProjectsList JSON: %s", string(rawJSON))
	}

	// Verify Resolve() matches both by configured [project] name ("devxp") and by directory slug ("first-mate-lab").
	byName, err := Resolve("devxp", "")
	if err != nil {
		t.Fatalf("Resolve by configured name failed: %v", err)
	}
	if byName.Slug != "first-mate-lab" || byName.Name != "devxp" {
		t.Errorf("Resolve(devxp) = %+v", byName)
	}
	bySlug, err := Resolve("first-mate-lab", "")
	if err != nil {
		t.Fatalf("Resolve by slug failed: %v", err)
	}
	if bySlug.Slug != "first-mate-lab" || bySlug.Name != "devxp" {
		t.Errorf("Resolve(first-mate-lab) = %+v", bySlug)
	}

	// 2. Legacy top-level fallback when [project] table is absent.
	legacyDir := filepath.Join(projectsDir, "legacy-proj")
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	legacyTOML := `
name = "legacy-display"
show_worktree_spaces = false
default_agent = "codex"
controller_template = "legacy-ctrl"
`
	if err := os.WriteFile(filepath.Join(legacyDir, "project.toml"), []byte(legacyTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	lp, err := Load(legacyDir)
	if err != nil {
		t.Fatalf("Load legacy top-level failed: %v", err)
	}
	if lp.Slug != "legacy-proj" || lp.Name != "legacy-display" || lp.ShowWorktreeSpaces || lp.DefaultAgent != "codex" || lp.ControllerTemplate != "legacy-ctrl" {
		t.Errorf("unexpected legacy project: %+v", lp)
	}
}
