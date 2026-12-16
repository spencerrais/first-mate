package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spencerrais/first-mate/internal/assets"
	"github.com/spencerrais/first-mate/internal/hc"
	"github.com/spencerrais/first-mate/internal/herdr"
	"github.com/spencerrais/first-mate/internal/project"
)

type recordedCall struct {
	bin  string
	args []string
}

type mockRunner struct {
	calls   []recordedCall
	handler func(bin string, args []string) ([]byte, []byte, error)
}

func (m *mockRunner) Run(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
	cp := append([]string(nil), args...)
	m.calls = append(m.calls, recordedCall{bin: name, args: cp})
	return m.handler(name, cp)
}

func gitExec(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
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

func setupTempEnv(t *testing.T) (home, workDir, projectsDir, repoRoot, mainWT string) {
	t.Helper()
	home = t.TempDir()
	workDir = filepath.Join(home, "Work")
	projectsDir = filepath.Join(workDir, "projects")
	t.Setenv("HOME", home)
	t.Setenv("UTREE_WORK_DIR", workDir)
	t.Setenv("FIRST_MATE_PROJECTS_DIR", projectsDir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("HERDR_APP_HOME", filepath.Join(home, ".config", "herdr-app"))
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	repoRoot = filepath.Join(workDir, "svc")
	mainWT = filepath.Join(repoRoot, "main")
	if err := os.MkdirAll(mainWT, 0o755); err != nil {
		t.Fatal(err)
	}
	gitExec(t, mainWT, "init", "-b", "main")
	gitExec(t, mainWT, "config", "user.name", "Test User")
	gitExec(t, mainWT, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(mainWT, "README.md"), []byte("# svc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainWT, ".gitignore"), []byte(".env\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainWT, ".env"), []byte("APP_ENV=dev\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitExec(t, mainWT, "add", "README.md", ".gitignore")
	gitExec(t, mainWT, "commit", "-m", "initial")
	return home, workDir, projectsDir, repoRoot, mainWT
}

func TestCLIInitProjectsAndSetupTempHome(t *testing.T) {
	ctx := context.Background()
	home, _, projectsDir, _, _ := setupTempEnv(t)

	var out, errBuf bytes.Buffer
	app := &App{Stdout: &out, Stderr: &errBuf}

	// 1. fm init with interspersed flags after positional args.
	if err := app.Run(ctx, []string{"init", "alpha-proj", "svc", "--default-agent", "codex"}); err != nil {
		t.Fatalf("fm init failed: %v", err)
	}
	var initRes project.InitResult
	if err := json.Unmarshal(out.Bytes(), &initRes); err != nil {
		t.Fatalf("parse fm init JSON: %v\nraw: %s", err, out.String())
	}
	if initRes.Slug != "alpha-proj" || initRes.DefaultAgent != "codex" || len(initRes.Repos) != 1 {
		t.Fatalf("unexpected init result: %+v", initRes)
	}

	// 2. fm projects --json matches sidebar mod schema.
	out.Reset()
	if err := app.Run(ctx, []string{"projects", "--json"}); err != nil {
		t.Fatalf("fm projects --json failed: %v", err)
	}
	var plist project.ProjectsList
	if err := json.Unmarshal(out.Bytes(), &plist); err != nil {
		t.Fatalf("parse fm projects JSON: %v\nraw: %s", err, out.String())
	}
	if plist.ProjectsDir != projectsDir {
		t.Errorf("projects_dir = %q, want %q", plist.ProjectsDir, projectsDir)
	}
	if len(plist.Projects) != 1 || plist.Projects[0].Slug != "alpha-proj" || !plist.Projects[0].ShowWorktreeSpaces {
		t.Fatalf("unexpected projects list: %+v", plist)
	}

	// 3. fm setup --dry-run then fm setup.
	out.Reset()
	if err := app.Run(ctx, []string{"setup", "--dry-run"}); err != nil {
		t.Fatalf("fm setup --dry-run failed: %v", err)
	}
	var dryRep assets.InstallReport
	if err := json.Unmarshal(out.Bytes(), &dryRep); err != nil {
		t.Fatalf("parse setup dry-run JSON: %v", err)
	}
	if !dryRep.DryRun || len(dryRep.Files) != 6 {
		t.Fatalf("unexpected dry-run report: %+v", dryRep)
	}

	out.Reset()
	if err := app.Run(ctx, []string{"setup"}); err != nil {
		t.Fatalf("fm setup failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "herdr-app", "layouts", "first-mate.json")); err != nil {
		t.Errorf("expected installed layout: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "herdr-core", "templates", "worker-codex.md")); err != nil {
		t.Errorf("expected installed template: %v", err)
	}
}

func TestCLIOpenDefaultAndCustomTemplate(t *testing.T) {
	ctx := context.Background()
	_, _, _, repoRoot, _ := setupTempEnv(t)

	// Init project.
	var initOut bytes.Buffer
	baseApp := &App{Stdout: &initOut, Stderr: &bytes.Buffer{}}
	if err := baseApp.Run(ctx, []string{"init", "lab", "svc"}); err != nil {
		t.Fatalf("init failed: %v", err)
	}
	var initRes project.InitResult
	_ = json.Unmarshal(initOut.Bytes(), &initRes)

	// Delete AGENTS.md to verify `fm open` restores it automatically.
	_ = os.Remove(filepath.Join(initRes.Dir, "AGENTS.md"))

	// Fake hc and herdr runners for `fm open lab`.
	hcMock := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			switch args[0] {
			case "ls":
				return []byte(`{"terminals":[]}`), nil, nil
			case "run":
				return []byte(`{"address":"t1q","name":"fm-lab","state":"live"}`), nil, nil
			default:
				return nil, nil, errors.New("unexpected hc call")
			}
		},
	}

	herdrLSCount := 0
	herdrMock := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			if args[0] == "ls" {
				herdrLSCount++
				switch herdrLSCount {
				case 1:
					return []byte(`{"spaces":[]}`), nil, nil
				case 2:
					b, _ := json.Marshal(herdr.ListResponse{
						Spaces: []herdr.Space{{
							ID:     "sp-lab",
							Name:   "fm:lab",
							Folder: initRes.Dir,
							Tabs:   []herdr.Tab{{ID: "tb-ph", Name: "1", Terminals: []herdr.TabTerminal{{Terminal: "t-sh"}}}},
						}},
					})
					return b, nil, nil
				default:
					b, _ := json.Marshal(herdr.ListResponse{
						Spaces: []herdr.Space{{
							ID:     "sp-lab",
							Name:   "fm:lab",
							Folder: initRes.Dir,
							Tabs: []herdr.Tab{
								{ID: "tb-ph", Name: "1", Terminals: []herdr.TabTerminal{{Terminal: "t-sh"}}},
								{ID: "adopt:tb:t1q", Name: "2", Terminals: []herdr.TabTerminal{{Terminal: "t1q"}}},
							},
						}},
					})
					return b, nil, nil
				}
			}
			return []byte(`{}`), nil, nil
		},
	}

	var out bytes.Buffer
	app := &App{
		HC: &hc.Client{
			Runner:        hcMock,
			RetryAttempts: 2,
			RetryDelay:    time.Millisecond,
			Sleep:         func(context.Context, time.Duration) error { return nil },
		},
		Herdr: &herdr.Client{
			Runner:       herdrMock,
			PollAttempts: 3,
			PollInterval: time.Millisecond,
			Sleep:        func(context.Context, time.Duration) error { return nil },
		},
		Stdout: &out,
		Stderr: &bytes.Buffer{},
	}

	if err := app.Run(ctx, []string{"open", "lab"}); err != nil {
		t.Fatalf("fm open failed: %v", err)
	}
	var openRes OpenResult
	if err := json.Unmarshal(out.Bytes(), &openRes); err != nil {
		t.Fatalf("parse open JSON: %v", err)
	}
	if !openRes.AgentsMDCreated || !openRes.SpaceCreated || !openRes.PlaceholderClosed || openRes.TerminalID != "t1q" {
		t.Fatalf("unexpected open result: %+v", openRes)
	}
	if _, err := os.Stat(filepath.Join(initRes.Dir, "AGENTS.md")); err != nil {
		t.Errorf("expected AGENTS.md recreated by fm open")
	}

	// Verify hc run passed --no-parent --keep --label project=lab --label role=first-mate --label herdr.space=sp-lab -- agy --add-dir <repoRoot> -i ...
	var runArgs []string
	for _, c := range hcMock.calls {
		if len(c.args) > 0 && c.args[0] == "run" {
			runArgs = c.args
		}
	}
	for _, required := range []string{"--bg", "--json", "--no-parent", "--keep", "project=lab", "role=first-mate", "herdr.space=sp-lab", "--", "agy", "--add-dir", repoRoot, "-i"} {
		if !slices.Contains(runArgs, required) {
			t.Errorf("hc run args missing %q: %v", required, runArgs)
		}
	}

	// Now test custom controller_template + --no-focus uses template + retry helper.
	customTOML := "name = \"lab\"\ndefault_agent = \"agy\"\ncontroller_template = \"custom-ctrl\"\nshow_worktree_spaces = true\n"
	if err := os.WriteFile(filepath.Join(initRes.Dir, "project.toml"), []byte(customTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	sendCalled := false
	hcCustom := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			switch args[0] {
			case "ls":
				return []byte(`{"terminals":[]}`), nil, nil
			case "run":
				return []byte(`{"address":"t2q","name":"fm-lab","state":"live","first_message":{"sent":false,"reason":"booting"}}`), nil, nil
			case "get":
				return []byte(`{"address":"t2q","state":"live","status":{"state":"idle"}}`), nil, nil
			case "send":
				sendCalled = true
				return []byte(`{"started":true,"turn":1}`), nil, nil
			default:
				return nil, nil, errors.New("unexpected hc call")
			}
		},
	}
	herdrExisting := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			if args[0] == "ls" {
				b, _ := json.Marshal(herdr.ListResponse{
					Spaces: []herdr.Space{{ID: "sp-lab", Name: "fm:lab", Folder: initRes.Dir}},
				})
				return b, nil, nil
			}
			return []byte(`{}`), nil, nil
		},
	}
	out.Reset()
	app2 := &App{
		HC: &hc.Client{
			Runner:        hcCustom,
			RetryAttempts: 2,
			RetryDelay:    time.Millisecond,
			Sleep:         func(context.Context, time.Duration) error { return nil },
		},
		Herdr:  &herdr.Client{Runner: herdrExisting},
		Stdout: &out,
		Stderr: &bytes.Buffer{},
	}
	if err := app2.Run(ctx, []string{"open", "lab", "--no-focus"}); err != nil {
		t.Fatalf("fm open custom template failed: %v", err)
	}
	if !sendCalled {
		t.Errorf("expected retry helper to call hc send for custom controller_template")
	}
	var openCustom OpenResult
	_ = json.Unmarshal(out.Bytes(), &openCustom)
	if openCustom.FirstMessage == nil || !openCustom.FirstMessage.Sent {
		t.Errorf("expected first_message.sent=true after retry, got %+v", openCustom.FirstMessage)
	}
}

func TestCLISpawnAgyCodexStatusAndRemoveFlows(t *testing.T) {
	ctx := context.Background()
	_, _, _, repoRoot, mainWT := setupTempEnv(t)

	// Init project.
	var out bytes.Buffer
	initApp := &App{Stdout: &out, Stderr: &bytes.Buffer{}}
	if err := initApp.Run(ctx, []string{"init", "lab", "svc"}); err != nil {
		t.Fatalf("init failed: %v", err)
	}
	var initRes project.InitResult
	_ = json.Unmarshal(out.Bytes(), &initRes)

	// 1. Spawn agy worker (visible feature worktree -> space name <wt>, --parent from HC_TERMINAL_ID).
	var spawnedRunArgs []string
	hcSpawn := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			spawnedRunArgs = args
			return []byte(`{"address":"t1s","name":"svc-feat1","state":"live"}`), nil, nil
		},
	}
	var spaceNewArgs []string
	herdrLS := 0
	wtExpected := filepath.Join(repoRoot, "feat1")
	herdrSpawn := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			if args[0] == "ls" {
				herdrLS++
				switch herdrLS {
				case 1:
					return []byte(`{"spaces":[]}`), nil, nil
				case 2:
					b, _ := json.Marshal(herdr.ListResponse{
						Spaces: []herdr.Space{{
							ID:     "sp-feat1",
							Name:   "feat1",
							Folder: wtExpected,
							Tabs:   []herdr.Tab{{ID: "tb-ph1", Name: "1", Terminals: []herdr.TabTerminal{{Terminal: "t-sh"}}}},
						}},
					})
					return b, nil, nil
				default:
					b, _ := json.Marshal(herdr.ListResponse{
						Spaces: []herdr.Space{{
							ID:     "sp-feat1",
							Name:   "feat1",
							Folder: wtExpected,
							Tabs: []herdr.Tab{
								{ID: "tb-ph1", Name: "1", Terminals: []herdr.TabTerminal{{Terminal: "t-sh"}}},
								{ID: "adopt:tb:t1s", Name: "2", Terminals: []herdr.TabTerminal{{Terminal: "t1s"}}},
							},
						}},
					})
					return b, nil, nil
				}
			}
			if len(args) >= 2 && args[1] == "space.new" {
				spaceNewArgs = args
			}
			return []byte(`{}`), nil, nil
		},
	}

	out.Reset()
	app := &App{
		HC: &hc.Client{
			Runner: hcSpawn,
			Sleep:  func(context.Context, time.Duration) error { return nil },
		},
		Herdr: &herdr.Client{
			Runner:       herdrSpawn,
			PollAttempts: 3,
			PollInterval: time.Millisecond,
			Sleep:        func(context.Context, time.Duration) error { return nil },
		},
		Stdout: &out,
		Stderr: &bytes.Buffer{},
		Getwd:  func() (string, error) { return initRes.Dir, nil },
		Getenv: func(k string) string {
			if k == "HC_TERMINAL_ID" {
				return "t1q"
			}
			return os.Getenv(k)
		},
	}

	if err := app.Run(ctx, []string{"spawn", "--repo", "svc", "--worktree", "feat1", "--task", "implement feature 1"}); err != nil {
		t.Fatalf("fm spawn agy failed: %v", err)
	}
	var spawnRes SpawnResult
	if err := json.Unmarshal(out.Bytes(), &spawnRes); err != nil {
		t.Fatalf("parse spawn JSON: %v", err)
	}
	if !spawnRes.WorktreeCreated || !spawnRes.EnvCopied || !spawnRes.SpaceCreated || !spawnRes.PlaceholderClosed {
		t.Fatalf("unexpected spawn result: %+v", spawnRes)
	}
	if spawnRes.SpaceName != "feat1" || spawnRes.Parent != "t1q" {
		t.Errorf("unexpected space/parent: %+v", spawnRes)
	}
	if !slices.Contains(spaceNewArgs, "feat1") {
		t.Errorf("expected feature worktree space name 'feat1', got %v", spaceNewArgs)
	}
	for _, req := range []string{"--parent", "t1q", "project=lab", "repo=svc", "worktree=feat1", "branch=feat1", "agent=agy", "role=worker", "herdr.space=sp-feat1", "--", "agy", "-i"} {
		if !slices.Contains(spawnedRunArgs, req) {
			t.Errorf("spawn hc run args missing %q: %v", req, spawnedRunArgs)
		}
	}
	// Verify prompt includes worker rules, task, and return-address instruction.
	promptArg := spawnedRunArgs[len(spawnedRunArgs)-1]
	if !strings.Contains(promptArg, "scoped worker agent") || !strings.Contains(promptArg, "implement feature 1") || !strings.Contains(promptArg, "hc send t1q") {
		t.Errorf("agy prompt missing expected sections:\n%s", promptArg)
	}

	// 2. Spawn codex worker with --hidden -> uses worker-codex template + retry helper, no Herdr calls!
	var codexRunArgs []string
	codexSendCalled := false
	hcCodex := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			switch args[0] {
			case "run":
				codexRunArgs = args
				return []byte(`{"address":"t2s","name":"svc-feat2","state":"live","first_message":{"sent":false,"reason":"starting"}}`), nil, nil
			case "get":
				return []byte(`{"address":"t2s","state":"live","status":{"state":"idle"}}`), nil, nil
			case "send":
				codexSendCalled = true
				return []byte(`{"started":true,"turn":1}`), nil, nil
			default:
				return nil, nil, errors.New("unexpected hc call")
			}
		},
	}
	herdrHidden := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			t.Errorf("herdr-app must not be called when --hidden is set: %v", args)
			return nil, nil, errors.New("unexpected herdr call")
		},
	}
	out.Reset()
	appCodex := &App{
		HC: &hc.Client{
			Runner:        hcCodex,
			RetryAttempts: 2,
			RetryDelay:    time.Millisecond,
			Sleep:         func(context.Context, time.Duration) error { return nil },
		},
		Herdr:  &herdr.Client{Runner: herdrHidden},
		Stdout: &out,
		Stderr: &bytes.Buffer{},
		Getwd:  func() (string, error) { return initRes.Dir, nil },
		Getenv: func(string) string { return "" },
	}
	if err := appCodex.Run(ctx, []string{"spawn", "--repo", "svc", "--worktree", "feat2", "--agent", "codex", "--hidden", "--task", "write tests"}); err != nil {
		t.Fatalf("fm spawn codex failed: %v", err)
	}
	if !codexSendCalled {
		t.Errorf("expected codex retry helper to invoke hc send")
	}
	if !slices.Contains(codexRunArgs, "worker-codex") {
		t.Errorf("expected worker-codex template in hc run args: %v", codexRunArgs)
	}
	if slices.Contains(codexRunArgs, "--") {
		t.Errorf("template run should not pass '--' separator: %v", codexRunArgs)
	}

	// 3. fm status lab --json (with hc ls omitting labels -> fallback to hc get).
	hcStatus := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			if args[0] == "ls" {
				return []byte(`{"terminals":[{"address":"t1q","name":"fm-lab","state":"live","status":"working"},{"address":"t1s","name":"svc-feat1","parent":"t1q","state":"live","status":"idle"}]}`), nil, nil
			}
			if args[0] == "get" && args[1] == "t1q" {
				return []byte(`{"address":"t1q","name":"fm-lab","state":"live","status":{"state":"working"},"labels":{"project":"lab","role":"first-mate"}}`), nil, nil
			}
			if args[0] == "get" && args[1] == "t1s" {
				return []byte(`{"address":"t1s","name":"svc-feat1","parent":"t1q","state":"live","status":{"state":"idle"},"labels":{"project":"lab","role":"worker","repo":"svc","worktree":"feat1","agent":"agy"}}`), nil, nil
			}
			return nil, nil, errors.New("unexpected")
		},
	}
	out.Reset()
	appStatus := &App{HC: &hc.Client{Runner: hcStatus}, Stdout: &out, Stderr: &bytes.Buffer{}}
	if err := appStatus.Run(ctx, []string{"status", "lab", "--json"}); err != nil {
		t.Fatalf("fm status --json failed: %v", err)
	}
	var stRep StatusReport
	if err := json.Unmarshal(out.Bytes(), &stRep); err != nil {
		t.Fatalf("parse status JSON: %v", err)
	}
	if len(stRep.Terminals) != 2 || stRep.Terminals[0].Role != "first-mate" || stRep.Terminals[1].Worktree != "feat1" {
		t.Fatalf("unexpected status report: %+v", stRep)
	}

	// 4. fm remove refuses dirty worktree BEFORE killing terminals or closing Herdr space!
	if err := os.WriteFile(filepath.Join(wtExpected, "dirty.txt"), []byte("uncommitted"), 0o644); err != nil {
		t.Fatal(err)
	}
	hcNoTouch := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			t.Errorf("hc should NOT be called when worktree is dirty: %v", args)
			return nil, nil, errors.New("unexpected")
		},
	}
	herdrNoTouch := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			t.Errorf("herdr-app should NOT be called when worktree is dirty: %v", args)
			return nil, nil, errors.New("unexpected")
		},
	}
	appDirtyRem := &App{
		HC:     &hc.Client{Runner: hcNoTouch},
		Herdr:  &herdr.Client{Runner: herdrNoTouch},
		Stdout: &bytes.Buffer{},
		Stderr: &bytes.Buffer{},
		Getwd:  func() (string, error) { return initRes.Dir, nil },
	}
	if err := appDirtyRem.Run(ctx, []string{"remove", "--repo", "svc", "--worktree", "feat1"}); err == nil {
		t.Fatalf("expected fm remove to refuse dirty worktree")
	}

	// Clean up dirty file, commit & merge feat1 into main, then run fm remove!
	_ = os.Remove(filepath.Join(wtExpected, "dirty.txt"))
	if err := os.WriteFile(filepath.Join(wtExpected, "done.txt"), []byte("merged"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitExec(t, wtExpected, "add", "done.txt")
	gitExec(t, wtExpected, "commit", "-m", "feat1 done")
	gitExec(t, mainWT, "merge", "--ff-only", "feat1")

	var killed, removed []string
	var closedSpaceArgs []string
	hcRem := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			switch args[0] {
			case "ls":
				b, _ := json.Marshal(map[string]any{
					"terminals": []map[string]any{
						{"address": "t1s", "state": "live", "cwd": wtExpected},
					},
				})
				return b, nil, nil
			case "get":
				b, _ := json.Marshal(map[string]any{
					"address": "t1s",
					"state":   "live",
					"cwd":     wtExpected,
					"labels":  map[string]string{"project": "lab", "repo": "svc", "worktree": "feat1"},
				})
				return b, nil, nil
			case "kill":
				killed = append(killed, args[len(args)-1])
				return []byte(`{}`), nil, nil
			case "rm":
				removed = append(removed, args[len(args)-1])
				return []byte(`{}`), nil, nil
			default:
				return nil, nil, errors.New("unexpected hc call")
			}
		},
	}
	herdrRem := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			if args[0] == "ls" {
				b, _ := json.Marshal(herdr.ListResponse{
					Spaces: []herdr.Space{{ID: "sp-feat1", Name: "feat1", Folder: wtExpected}},
				})
				return b, nil, nil
			}
			closedSpaceArgs = args
			return []byte(`{}`), nil, nil
		},
	}
	out.Reset()
	appRem := &App{
		HC:     &hc.Client{Runner: hcRem},
		Herdr:  &herdr.Client{Runner: herdrRem},
		Stdout: &out,
		Stderr: &bytes.Buffer{},
		Getwd:  func() (string, error) { return initRes.Dir, nil },
	}
	if err := appRem.Run(ctx, []string{"remove", "--repo", "svc", "--worktree", "feat1"}); err != nil {
		t.Fatalf("fm remove failed: %v", err)
	}
	var remRep RemoveReport
	if err := json.Unmarshal(out.Bytes(), &remRep); err != nil {
		t.Fatalf("parse remove JSON: %v", err)
	}
	if !remRep.WorktreeRemoved || !remRep.BranchDeleted || remRep.SpaceClosed != "sp-feat1" {
		t.Fatalf("unexpected remove report: %+v", remRep)
	}
	if !slices.Equal(killed, []string{"t1s"}) || !slices.Equal(removed, []string{"t1s"}) {
		t.Errorf("expected kill+rm of t1s, got killed=%v removed=%v", killed, removed)
	}
	wantClose := []string{"do", "space.close", "--id", "sp-feat1", "--confirmed", "true"}
	if !slices.Equal(closedSpaceArgs, wantClose) {
		t.Errorf("space.close args = %v, want %v", closedSpaceArgs, wantClose)
	}
}

func TestCLISpawnDefaultBranchSpaceNameAndTableOutputs(t *testing.T) {
	ctx := context.Background()
	_, _, _, _, mainWT := setupTempEnv(t)

	var out bytes.Buffer
	baseApp := &App{Stdout: &out, Stderr: &bytes.Buffer{}}
	if err := baseApp.Run(ctx, []string{"init", "lab", "svc"}); err != nil {
		t.Fatalf("init failed: %v", err)
	}
	var initRes project.InitResult
	_ = json.Unmarshal(out.Bytes(), &initRes)

	// Table output for `fm projects`.
	out.Reset()
	if err := baseApp.Run(ctx, []string{"projects"}); err != nil {
		t.Fatalf("fm projects table failed: %v", err)
	}
	if !strings.Contains(out.String(), "SLUG") || !strings.Contains(out.String(), "lab") {
		t.Errorf("unexpected projects table output:\n%s", out.String())
	}

	// Spawning on default branch (`main`) names the Herdr space `<repo>--<wt>` (`svc--main`).
	var spaceNewArgs []string
	herdrLS := 0
	herdrMock := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			if args[0] == "ls" {
				herdrLS++
				if herdrLS == 1 {
					return []byte(`{"spaces":[]}`), nil, nil
				}
				b, _ := json.Marshal(herdr.ListResponse{
					Spaces: []herdr.Space{{
						ID:     "sp-main",
						Name:   "svc--main",
						Folder: mainWT,
						Tabs: []herdr.Tab{
							{ID: "tb-1", Name: "1", Terminals: []herdr.TabTerminal{{Terminal: "t-sh"}}},
							{ID: "adopt:tb:t9s", Name: "2", Terminals: []herdr.TabTerminal{{Terminal: "t9s"}}},
						},
					}},
				})
				return b, nil, nil
			}
			if len(args) >= 2 && args[1] == "space.new" {
				spaceNewArgs = args
			}
			return []byte(`{}`), nil, nil
		},
	}
	hcMock := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			if args[0] == "run" {
				return []byte(`{"address":"t9s","name":"svc-main","state":"live"}`), nil, nil
			}
			if args[0] == "ls" {
				return []byte(`{"terminals":[{"address":"t9s","name":"svc-main","state":"live","status":"working","labels":{"project":"lab","role":"worker","repo":"svc","worktree":"main","agent":"agy"}}]}`), nil, nil
			}
			return nil, nil, errors.New("unexpected")
		},
	}

	out.Reset()
	app := &App{
		HC: &hc.Client{Runner: hcMock},
		Herdr: &herdr.Client{
			Runner:       herdrMock,
			PollAttempts: 2,
			PollInterval: time.Millisecond,
			Sleep:        func(context.Context, time.Duration) error { return nil },
		},
		Stdout: &out,
		Stderr: &bytes.Buffer{},
		Getwd:  func() (string, error) { return initRes.Dir, nil },
		Getenv: func(string) string { return "" },
	}
	if err := app.Run(ctx, []string{"spawn", "--repo", "svc", "--worktree", "main", "--task", "audit main"}); err != nil {
		t.Fatalf("fm spawn on default branch failed: %v", err)
	}
	if !slices.Contains(spaceNewArgs, "svc--main") {
		t.Errorf("expected default branch space name 'svc--main', got %v", spaceNewArgs)
	}

	// Table output for `fm status`.
	out.Reset()
	if err := app.Run(ctx, []string{"status", "lab"}); err != nil {
		t.Fatalf("fm status table failed: %v", err)
	}
	if !strings.Contains(out.String(), "ID") || !strings.Contains(out.String(), "svc-main") {
		t.Errorf("unexpected status table output:\n%s", out.String())
	}
}
