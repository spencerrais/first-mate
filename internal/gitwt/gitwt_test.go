package gitwt

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitExec(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(CleanGitEnv(os.Environ()),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Test User",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test User",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git -C %s %v failed: %v\n%s", dir, args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

// setupSiblingRepo creates a sibling-layout repo at <tmp>/<name>/<defaultBranch>
// with an initial commit and optional .env file.
func setupSiblingRepo(t *testing.T, name, defaultBranch string) (repoRoot, mainWT string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	base := t.TempDir()
	repoRoot = filepath.Join(base, name)
	mainWT = filepath.Join(repoRoot, defaultBranch)
	if err := os.MkdirAll(mainWT, 0o755); err != nil {
		t.Fatal(err)
	}
	gitExec(t, mainWT, "init", "-b", defaultBranch)
	gitExec(t, mainWT, "config", "user.name", "Test User")
	gitExec(t, mainWT, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(mainWT, "README.md"), []byte("# "+name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitExec(t, mainWT, "add", "README.md")
	gitExec(t, mainWT, "commit", "-m", "initial commit")
	return repoRoot, mainWT
}

func TestDefaultBranchDetectionPriority(t *testing.T) {
	ctx := context.Background()

	// 1. Local master (no main, no origin/HEAD, no .utree/config.toml)
	repoMaster, _ := setupSiblingRepo(t, "legacy", "master")
	info, err := InspectRepo(ctx, repoMaster)
	if err != nil {
		t.Fatalf("InspectRepo master: %v", err)
	}
	if info.DefaultBranch != "master" {
		t.Errorf("expected master, got %q", info.DefaultBranch)
	}

	// 2. Local main
	repoMain, mainWT := setupSiblingRepo(t, "modern", "main")
	info, err = InspectRepo(ctx, repoMain)
	if err != nil {
		t.Fatalf("InspectRepo main: %v", err)
	}
	if info.DefaultBranch != "main" {
		t.Errorf("expected main, got %q", info.DefaultBranch)
	}

	// 3. origin/HEAD takes precedence over local main
	originBare := filepath.Join(t.TempDir(), "origin.git")
	if err := os.MkdirAll(originBare, 0o755); err != nil {
		t.Fatal(err)
	}
	gitExec(t, originBare, "init", "--bare", "-b", "trunk")
	gitExec(t, mainWT, "checkout", "-b", "trunk")
	gitExec(t, mainWT, "remote", "add", "origin", originBare)
	gitExec(t, mainWT, "push", "-u", "origin", "trunk")
	gitExec(t, mainWT, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/trunk")
	gitExec(t, mainWT, "checkout", "main")

	info, err = InspectRepo(ctx, repoMain)
	if err != nil {
		t.Fatalf("InspectRepo origin/HEAD: %v", err)
	}
	if info.DefaultBranch != "trunk" {
		t.Errorf("expected trunk from origin/HEAD, got %q", info.DefaultBranch)
	}

	// 4. .utree/config.toml overrides origin/HEAD
	utreeDir := filepath.Join(repoMain, ".utree")
	if err := os.MkdirAll(utreeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(utreeDir, "config.toml"), []byte("default_branch = \"release\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err = InspectRepo(ctx, repoMain)
	if err != nil {
		t.Fatalf("InspectRepo .utree/config.toml: %v", err)
	}
	if info.DefaultBranch != "release" {
		t.Errorf("expected release from .utree/config.toml, got %q", info.DefaultBranch)
	}
}

func TestWorktreeCreateReuseBranchAndCopyEnv(t *testing.T) {
	ctx := context.Background()
	repoRoot, mainWT := setupSiblingRepo(t, "app", "main")

	// Seed .env in main worktree.
	envContent := "SECRET_KEY=top-secret\n"
	if err := os.WriteFile(filepath.Join(mainWT, ".env"), []byte(envContent), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Create new feature worktree and branch.
	res, err := CreateWorktree(ctx, CreateOptions{
		RepoRoot: repoRoot,
		Worktree: "feat-alpha",
	})
	if err != nil {
		t.Fatalf("CreateWorktree feat-alpha: %v", err)
	}
	if !res.Created || res.ReusedBranch {
		t.Errorf("expected Created=true, ReusedBranch=false; got %+v", res)
	}
	if res.Branch != "feat-alpha" {
		t.Errorf("Branch = %q, want feat-alpha", res.Branch)
	}
	if res.Path != filepath.Join(repoRoot, "feat-alpha") {
		t.Errorf("Path = %q, want %q", res.Path, filepath.Join(repoRoot, "feat-alpha"))
	}
	if !res.EnvCopied {
		t.Errorf("expected EnvCopied=true")
	}
	copiedEnv, err := os.ReadFile(filepath.Join(res.Path, ".env"))
	if err != nil || string(copiedEnv) != envContent {
		t.Errorf("copied .env mismatch: got %q, err=%v", string(copiedEnv), err)
	}

	// 2. Idempotent reuse when target worktree already exists.
	reusedRes, err := CreateWorktree(ctx, CreateOptions{
		RepoRoot: repoRoot,
		Worktree: "feat-alpha",
	})
	if err != nil {
		t.Fatalf("CreateWorktree idempotent reuse: %v", err)
	}
	if reusedRes.Created {
		t.Errorf("expected Created=false on existing worktree")
	}
	if reusedRes.EnvCopied {
		t.Errorf("expected EnvCopied=false when .env already exists")
	}

	// 3. Reuse an existing local branch that is not checked out anywhere.
	gitExec(t, mainWT, "branch", "existing-branch")
	existRes, err := CreateWorktree(ctx, CreateOptions{
		RepoRoot: repoRoot,
		Worktree: "existing-wt",
		Branch:   "existing-branch",
	})
	if err != nil {
		t.Fatalf("CreateWorktree existing branch: %v", err)
	}
	if !existRes.Created || !existRes.ReusedBranch {
		t.Errorf("expected Created=true, ReusedBranch=true; got %+v", existRes)
	}
	if existRes.Branch != "existing-branch" {
		t.Errorf("Branch = %q, want existing-branch", existRes.Branch)
	}
	if !existRes.EnvCopied {
		t.Errorf("expected .env copied into existing-wt")
	}
}

func TestDirtyRefusalAndForceRemoval(t *testing.T) {
	ctx := context.Background()
	repoRoot, _ := setupSiblingRepo(t, "dirtyrepo", "main")

	wt, err := CreateWorktree(ctx, CreateOptions{
		RepoRoot: repoRoot,
		Worktree: "wip",
	})
	if err != nil {
		t.Fatalf("CreateWorktree wip: %v", err)
	}

	// Make worktree dirty with an untracked file.
	if err := os.WriteFile(filepath.Join(wt.Path, "untracked.txt"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Refuse removal without --force.
	_, err = RemoveWorktree(ctx, RemoveOptions{
		RepoRoot: repoRoot,
		Worktree: "wip",
		Force:    false,
	})
	if !errors.Is(err, ErrWorktreeDirty) {
		t.Fatalf("expected ErrWorktreeDirty, got %v", err)
	}
	if _, statErr := os.Stat(wt.Path); statErr != nil {
		t.Errorf("dirty worktree should still exist after refusal")
	}

	// Force removal succeeds.
	rem, err := RemoveWorktree(ctx, RemoveOptions{
		RepoRoot: repoRoot,
		Worktree: "wip",
		Force:    true,
	})
	if err != nil {
		t.Fatalf("RemoveWorktree --force failed: %v", err)
	}
	if !rem.WorktreeRemoved {
		t.Errorf("expected WorktreeRemoved=true")
	}
	if _, statErr := os.Stat(wt.Path); !os.IsNotExist(statErr) {
		t.Errorf("worktree directory should be removed after --force")
	}

	// Refusing to remove the primary worktree.
	_, err = RemoveWorktree(ctx, RemoveOptions{
		RepoRoot: repoRoot,
		Worktree: "main",
		Force:    true,
	})
	if !errors.Is(err, ErrPrimaryWorktree) {
		t.Fatalf("expected ErrPrimaryWorktree when attempting to remove main, got %v", err)
	}
}

func TestBranchDeletionMergedUnmergedAndRemoteSafety(t *testing.T) {
	ctx := context.Background()
	repoRoot, mainWT := setupSiblingRepo(t, "branchtest", "main")

	// Set up a bare origin remote to verify remote branches are NEVER deleted.
	originBare := filepath.Join(t.TempDir(), "origin.git")
	if err := os.MkdirAll(originBare, 0o755); err != nil {
		t.Fatal(err)
	}
	gitExec(t, originBare, "init", "--bare", "-b", "main")
	gitExec(t, mainWT, "remote", "add", "origin", originBare)
	gitExec(t, mainWT, "push", "-u", "origin", "main")

	// Case 1: Merged branch -> auto-deleted with git branch -d.
	mergedWT, err := CreateWorktree(ctx, CreateOptions{RepoRoot: repoRoot, Worktree: "merged-feat"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mergedWT.Path, "merged.txt"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitExec(t, mergedWT.Path, "add", "merged.txt")
	gitExec(t, mergedWT.Path, "commit", "-m", "merged work")
	gitExec(t, mainWT, "merge", "--ff-only", "merged-feat")

	remMerged, err := RemoveWorktree(ctx, RemoveOptions{RepoRoot: repoRoot, Worktree: "merged-feat"})
	if err != nil {
		t.Fatalf("RemoveWorktree merged-feat: %v", err)
	}
	if !remMerged.BranchDeleted || remMerged.BranchDeletedForced {
		t.Errorf("expected BranchDeleted=true, BranchDeletedForced=false; got %+v", remMerged)
	}
	if localBranchExists(ctx, mainWT, "merged-feat") {
		t.Errorf("expected merged local branch to be deleted")
	}

	// Case 2: Unmerged branch without --delete-branch -> preserved.
	unmergedWT, err := CreateWorktree(ctx, CreateOptions{RepoRoot: repoRoot, Worktree: "unmerged-feat"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unmergedWT.Path, "wip.txt"), []byte("wip\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitExec(t, unmergedWT.Path, "add", "wip.txt")
	gitExec(t, unmergedWT.Path, "commit", "-m", "unmerged work")

	remUnmerged, err := RemoveWorktree(ctx, RemoveOptions{RepoRoot: repoRoot, Worktree: "unmerged-feat"})
	if err != nil {
		t.Fatalf("RemoveWorktree unmerged-feat: %v", err)
	}
	if remUnmerged.BranchDeleted || remUnmerged.BranchKeptReason != "unmerged" {
		t.Errorf("expected BranchDeleted=false, BranchKeptReason=unmerged; got %+v", remUnmerged)
	}
	if !localBranchExists(ctx, mainWT, "unmerged-feat") {
		t.Errorf("expected unmerged local branch to be preserved")
	}

	// Case 3: Unmerged branch WITH --delete-branch -> local deleted with -D, remote untouched!
	remoteWT, err := CreateWorktree(ctx, CreateOptions{RepoRoot: repoRoot, Worktree: "force-del"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(remoteWT.Path, "r.txt"), []byte("remote\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitExec(t, remoteWT.Path, "add", "r.txt")
	gitExec(t, remoteWT.Path, "commit", "-m", "remote work")
	gitExec(t, remoteWT.Path, "push", "-u", "origin", "force-del")

	remForced, err := RemoveWorktree(ctx, RemoveOptions{
		RepoRoot:     repoRoot,
		Worktree:     "force-del",
		DeleteBranch: true,
	})
	if err != nil {
		t.Fatalf("RemoveWorktree --delete-branch: %v", err)
	}
	if !remForced.BranchDeleted || !remForced.BranchDeletedForced {
		t.Errorf("expected BranchDeleted=true, BranchDeletedForced=true; got %+v", remForced)
	}
	if localBranchExists(ctx, mainWT, "force-del") {
		t.Errorf("expected local branch force-del to be deleted")
	}
	// Verify remote branch STILL exists on origin!
	remoteRefs := gitExec(t, originBare, "for-each-ref", "--format=%(refname:short)", "refs/heads/force-del")
	if remoteRefs != "force-del" {
		t.Errorf("remote branch force-del must NEVER be deleted, got %q", remoteRefs)
	}
}

func TestPlainRepoWorktreeLayout(t *testing.T) {
	ctx := context.Background()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	base := t.TempDir()
	plainRepo := filepath.Join(base, "myplain")
	if err := os.MkdirAll(plainRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	gitExec(t, plainRepo, "init", "-b", "main")
	gitExec(t, plainRepo, "config", "user.name", "Test User")
	gitExec(t, plainRepo, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(plainRepo, "app.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plainRepo, ".gitignore"), []byte(".env\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plainRepo, ".env"), []byte("FOO=bar\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitExec(t, plainRepo, "add", "app.go", ".gitignore")
	gitExec(t, plainRepo, "commit", "-m", "init")

	info, err := InspectRepo(ctx, plainRepo)
	if err != nil {
		t.Fatalf("InspectRepo plain: %v", err)
	}
	if info.Layout != LayoutPlain {
		t.Errorf("expected LayoutPlain, got %q", info.Layout)
	}

	wt, err := CreateWorktree(ctx, CreateOptions{
		RepoRoot: plainRepo,
		Worktree: "fix-bug",
	})
	if err != nil {
		t.Fatalf("CreateWorktree plain: %v", err)
	}
	wantPath := filepath.Join(base, "myplain--fix-bug")
	if wt.Path != wantPath {
		t.Errorf("plain worktree path = %q, want %q", wt.Path, wantPath)
	}
	if !wt.EnvCopied {
		t.Errorf("expected .env copied into plain sibling worktree")
	}

	// Ensure plain repo stays clean (worktree is sibling, not nested inside plainRepo).
	dirty, _, err := IsDirty(ctx, plainRepo)
	if err != nil {
		t.Fatal(err)
	}
	// Note: .env is untracked unless ignored; verify fix-bug directory is NOT inside plainRepo.
	if _, err := os.Stat(filepath.Join(plainRepo, "fix-bug")); !os.IsNotExist(err) {
		t.Errorf("plain repo should not contain nested worktree dir")
	}
	_ = dirty

	rem, err := RemoveWorktree(ctx, RemoveOptions{
		RepoRoot: plainRepo,
		Worktree: "fix-bug",
	})
	if err != nil {
		t.Fatalf("RemoveWorktree plain: %v", err)
	}
	if !rem.WorktreeRemoved || !rem.BranchDeleted {
		t.Errorf("expected WorktreeRemoved=true and merged BranchDeleted=true; got %+v", rem)
	}
}

func TestLoadHerdrConfigAndRenderSpaceName(t *testing.T) {
	home := t.TempDir()
	xdg := filepath.Join(home, ".config")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)

	repoRoot := filepath.Join(home, "Work", "demo")
	if err := os.MkdirAll(repoRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Defaults when no config files exist.
	def := LoadHerdrConfig(repoRoot)
	if !def.OpenChangesPanel || def.NameTemplate != "auto" || len(def.Argv) != 0 {
		t.Fatalf("unexpected defaults: %+v", def)
	}

	// 2. Global ~/.config/utree/config.toml sets defaults.
	globalDir := filepath.Join(xdg, "utree")
	if err := os.MkdirAll(globalDir, 0o755); err != nil {
		t.Fatal(err)
	}
	globalTOML := `
[herdr]
argv = ["pi", "--fast"]
open_changes_panel = false
name_template = "{repo}/{worktree}"
`
	if err := os.WriteFile(filepath.Join(globalDir, "config.toml"), []byte(globalTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	fromGlobal := LoadHerdrConfig(repoRoot)
	if fromGlobal.OpenChangesPanel || fromGlobal.NameTemplate != "{repo}/{worktree}" || len(fromGlobal.Argv) != 2 || fromGlobal.Argv[0] != "pi" {
		t.Fatalf("unexpected global config: %+v", fromGlobal)
	}

	// 3. Repo-local .utree/config.toml overrides selected fields.
	localDir := filepath.Join(repoRoot, ".utree")
	if err := os.MkdirAll(localDir, 0o755); err != nil {
		t.Fatal(err)
	}
	localTOML := `
[herdr]
open_changes_panel = true
argv = []
`
	if err := os.WriteFile(filepath.Join(localDir, "config.toml"), []byte(localTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	merged := LoadHerdrConfig(repoRoot)
	if !merged.OpenChangesPanel || merged.NameTemplate != "{repo}/{worktree}" || len(merged.Argv) != 0 {
		t.Fatalf("unexpected merged config: %+v", merged)
	}

	// 4. RenderSpaceName checks.
	if got := RenderSpaceName("auto", "svc", "main", "main", true); got != "svc--main" {
		t.Errorf("auto default branch = %q, want svc--main", got)
	}
	if got := RenderSpaceName("auto", "svc", "feat-1", "feat-1", false); got != "feat-1" {
		t.Errorf("auto feature branch = %q, want feat-1", got)
	}
	if got := RenderSpaceName("{repo}/{branch}", "svc", "wt-1", "feat/x", false); got != "svc/feat/x" {
		t.Errorf("custom template = %q, want svc/feat/x", got)
	}
	if got := RenderSpaceName("{{repo}}--{{wt}}", "svc", "wt-1", "feat/x", false); got != "svc--wt-1" {
		t.Errorf("double-brace template = %q, want svc--wt-1", got)
	}
}

func TestCleanGitEnvAndInheritedGitDirIsolation(t *testing.T) {
	in := []string{
		"PATH=/usr/bin",
		"GIT_DIR=/tmp/outer/.git",
		"GIT_WORK_TREE=/tmp/outer",
		"GIT_INDEX_FILE=/tmp/outer/.git/index",
		"GIT_COMMON_DIR=/tmp/outer/.git",
		"GIT_OBJECT_DIRECTORY=/tmp/outer/.git/objects",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES=/tmp/alt",
		"GIT_PREFIX=subdir/",
		"GIT_AUTHOR_NAME=Tester",
		"GIT_CONFIG_GLOBAL=/dev/null",
	}
	got := CleanGitEnv(in)
	want := map[string]bool{
		"PATH=/usr/bin":               true,
		"GIT_AUTHOR_NAME=Tester":      true,
		"GIT_CONFIG_GLOBAL=/dev/null": true,
	}
	if len(got) != len(want) {
		t.Fatalf("CleanGitEnv returned %v, want keys %v", got, want)
	}
	for _, entry := range got {
		if !want[entry] {
			t.Errorf("unexpected env entry retained: %q", entry)
		}
	}

	// Simulate running inside a git hook where GIT_DIR et al. point at an outer repo.
	ctx := context.Background()
	_, decoyMain := setupSiblingRepo(t, "decoy", "main")
	decoyGitDir := filepath.Join(decoyMain, ".git")
	decoyHeadBefore := gitExec(t, decoyMain, "rev-parse", "HEAD")

	t.Setenv("GIT_DIR", decoyGitDir)
	t.Setenv("GIT_WORK_TREE", decoyMain)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(decoyGitDir, "index"))
	t.Setenv("GIT_COMMON_DIR", decoyGitDir)
	t.Setenv("GIT_OBJECT_DIRECTORY", filepath.Join(decoyGitDir, "objects"))
	t.Setenv("GIT_ALTERNATE_OBJECT_DIRECTORIES", filepath.Join(decoyGitDir, "objects"))
	t.Setenv("GIT_PREFIX", "nested/")

	// Create and manipulate a separate repo while GIT_DIR points at decoy.
	repoRoot, mainWT := setupSiblingRepo(t, "target", "main")

	info, err := InspectRepo(ctx, repoRoot)
	if err != nil {
		t.Fatalf("InspectRepo with GIT_DIR set: %v", err)
	}
	if info.Layout != LayoutSibling || info.DefaultBranch != "main" || realPath(info.DefaultWorktreePath) != realPath(mainWT) {
		t.Fatalf("unexpected InspectRepo result: %+v", info)
	}

	created, err := CreateWorktree(ctx, CreateOptions{
		RepoRoot: repoRoot,
		Worktree: "hook-safe",
	})
	if err != nil {
		t.Fatalf("CreateWorktree with GIT_DIR set: %v", err)
	}
	if !created.Created || created.Branch != "hook-safe" {
		t.Fatalf("unexpected CreateWorktree result: %+v", created)
	}

	dirty, _, err := IsDirty(ctx, created.Path)
	if err != nil || dirty {
		t.Fatalf("IsDirty(created) = (%v, %v), want (false, nil)", dirty, err)
	}

	removed, err := RemoveWorktree(ctx, RemoveOptions{
		RepoRoot: repoRoot,
		Worktree: "hook-safe",
	})
	if err != nil || !removed.WorktreeRemoved || !removed.BranchDeleted {
		t.Fatalf("RemoveWorktree with GIT_DIR set = (%+v, %v), want removed+deleted", removed, err)
	}

	// Verify the outer decoy repo was completely untouched.
	decoyHeadAfter := gitExec(t, decoyMain, "rev-parse", "HEAD")
	if decoyHeadAfter != decoyHeadBefore {
		t.Errorf("decoy HEAD changed from %s to %s", decoyHeadBefore, decoyHeadAfter)
	}
	decoyBare := gitExec(t, decoyMain, "rev-parse", "--is-bare-repository")
	if decoyBare != "false" {
		t.Errorf("decoy bare = %q, want false", decoyBare)
	}
	decoyWTs, err := ListWorktrees(ctx, decoyMain)
	if err != nil {
		t.Fatalf("ListWorktrees(decoy): %v", err)
	}
	if len(decoyWTs) != 1 || realPath(decoyWTs[0].Path) != realPath(decoyMain) {
		t.Errorf("decoy worktrees unexpectedly modified: %+v", decoyWTs)
	}
}
