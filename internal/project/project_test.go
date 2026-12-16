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
	if !strings.Contains(string(agentsData), "Delegate all code/file edits inside member repos to workers") {
		t.Errorf("AGENTS.md missing delegation rule")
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

	// Re-init with --force succeeds.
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
}
