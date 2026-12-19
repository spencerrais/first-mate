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
	"github.com/spencerrais/first-mate/internal/gitwt"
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
	cmd.Env = append(gitwt.CleanGitEnv(os.Environ()),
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
	if !dryRep.DryRun || len(dryRep.Files) != 7 {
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
	if _, err := os.Stat(filepath.Join(home, ".config", "herdr-core", "templates", "worker-pi.md")); err != nil {
		t.Errorf("expected installed worker-pi template: %v", err)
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

	// 2. Spawn codex worker with --hidden and no --model -> uses explicit codex --no-daemon -- <rules+task>, no Herdr calls!
	var codexRunArgs []string
	hcCodex := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			if args[0] == "run" {
				codexRunArgs = args
				return []byte(`{"address":"t2s","name":"svc-feat2","state":"live"}`), nil, nil
			}
			return nil, nil, errors.New("unexpected hc call for codex")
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
		HC:     &hc.Client{Runner: hcCodex},
		Herdr:  &herdr.Client{Runner: herdrHidden},
		Stdout: &out,
		Stderr: &bytes.Buffer{},
		Getwd:  func() (string, error) { return initRes.Dir, nil },
		Getenv: func(string) string { return "" },
	}
	if err := appCodex.Run(ctx, []string{"spawn", "--repo", "svc", "--worktree", "feat2", "--agent", "codex", "--hidden", "--task", "write tests"}); err != nil {
		t.Fatalf("fm spawn codex failed: %v", err)
	}
	var codexSpawnRes SpawnResult
	if err := json.Unmarshal(out.Bytes(), &codexSpawnRes); err != nil {
		t.Fatalf("decode codex spawn JSON: %v", err)
	}
	if codexSpawnRes.Agent != "codex" || codexSpawnRes.Model != "" || codexSpawnRes.FirstMessage == nil || !codexSpawnRes.FirstMessage.Sent {
		t.Errorf("unexpected codex spawn result: %+v", codexSpawnRes)
	}
	sepIdx := slices.Index(codexRunArgs, "--")
	if sepIdx < 0 || sepIdx+5 != len(codexRunArgs) {
		t.Fatalf("expected '-- codex --no-daemon -- <prompt>' tail in hc run args: %v", codexRunArgs)
	}
	if !slices.Equal(codexRunArgs[sepIdx:sepIdx+4], []string{"--", "codex", "--no-daemon", "--"}) {
		t.Errorf("unexpected codex argv prefix: %v", codexRunArgs[sepIdx:])
	}
	if slices.Contains(codexRunArgs, "--model") {
		t.Errorf("codex spawn without --model must not pass --model: %v", codexRunArgs)
	}
	codexPromptArg := codexRunArgs[len(codexRunArgs)-1]
	if !strings.Contains(codexPromptArg, "scoped worker agent") || !strings.Contains(codexPromptArg, "write tests") {
		t.Errorf("codex prompt missing expected content:\n%s", codexPromptArg)
	}

	// 2b. Spawn pi worker with --model -> passes pi --model <model> --append-system-prompt <rules> -- <task>.
	var piRunArgs []string
	hcPi := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			if args[0] == "run" {
				piRunArgs = args
				return []byte(`{"address":"t3s","name":"svc-feat3","state":"live"}`), nil, nil
			}
			return nil, nil, errors.New("unexpected hc call for pi")
		},
	}
	out.Reset()
	appPi := &App{
		HC:     &hc.Client{Runner: hcPi},
		Herdr:  &herdr.Client{Runner: herdrHidden},
		Stdout: &out,
		Stderr: &bytes.Buffer{},
		Getwd:  func() (string, error) { return initRes.Dir, nil },
		Getenv: func(k string) string {
			if k == "HC_TERMINAL_ID" {
				return "t1q"
			}
			return ""
		},
	}
	if err := appPi.Run(ctx, []string{"spawn", "--repo", "svc", "--worktree", "feat3", "--agent", "pi", "--model", "local-glimmer/muse-glimmer-1.5-30b", "--hidden", "--task", "refactor parser"}); err != nil {
		t.Fatalf("fm spawn pi failed: %v", err)
	}
	var piSpawnRes SpawnResult
	if err := json.Unmarshal(out.Bytes(), &piSpawnRes); err != nil {
		t.Fatalf("decode pi spawn JSON: %v", err)
	}
	if piSpawnRes.Agent != "pi" || piSpawnRes.Model != "local-glimmer/muse-glimmer-1.5-30b" || piSpawnRes.FirstMessage == nil || !piSpawnRes.FirstMessage.Sent {
		t.Errorf("unexpected pi spawn result: %+v", piSpawnRes)
	}
	for _, req := range []string{"agent=pi", "model=local-glimmer/muse-glimmer-1.5-30b", "pi", "--model", "local-glimmer/muse-glimmer-1.5-30b", "--append-system-prompt"} {
		if !slices.Contains(piRunArgs, req) {
			t.Errorf("pi hc run args missing %q: %v", req, piRunArgs)
		}
	}
	piTaskArg := piRunArgs[len(piRunArgs)-1]
	if !strings.Contains(piTaskArg, "refactor parser") || !strings.Contains(piTaskArg, "hc send t1q") {
		t.Errorf("pi task arg missing expected content:\n%s", piTaskArg)
	}

	// 2c. Project default_agent=pi + default_model inherits automatically, and does not leak to --agent agy.
	var piInitOut bytes.Buffer
	piInitApp := &App{Stdout: &piInitOut, Stderr: &bytes.Buffer{}}
	if err := piInitApp.Run(ctx, []string{"init", "glimmer-lab", "svc", "--default-agent", "pi", "--default-model", "local-glimmer/muse-glimmer-1.5-30b"}); err != nil {
		t.Fatalf("init glimmer-lab failed: %v", err)
	}
	var glimmerInit project.InitResult
	if err := json.Unmarshal(piInitOut.Bytes(), &glimmerInit); err != nil {
		t.Fatalf("decode glimmer-lab init: %v", err)
	}
	var inheritedArgs []string
	hcInherit := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			inheritedArgs = args
			return []byte(`{"address":"t4s","name":"svc-feat4","state":"live"}`), nil, nil
		},
	}
	out.Reset()
	appInherit := &App{
		HC:     &hc.Client{Runner: hcInherit},
		Herdr:  &herdr.Client{Runner: herdrHidden},
		Stdout: &out,
		Stderr: &bytes.Buffer{},
		Getwd:  func() (string, error) { return glimmerInit.Dir, nil },
		Getenv: func(string) string { return "" },
	}
	if err := appInherit.Run(ctx, []string{"spawn", "--repo", "svc", "--worktree", "feat4", "--hidden", "--task", "inherit model"}); err != nil {
		t.Fatalf("spawn inherited pi failed: %v", err)
	}
	if !slices.Contains(inheritedArgs, "local-glimmer/muse-glimmer-1.5-30b") || !slices.Contains(inheritedArgs, "model=local-glimmer/muse-glimmer-1.5-30b") {
		t.Errorf("expected inherited default_model in hc args: %v", inheritedArgs)
	}
	out.Reset()
	if err := appInherit.Run(ctx, []string{"spawn", "--repo", "svc", "--worktree", "feat5", "--agent", "agy", "--hidden", "--task", "override agent"}); err != nil {
		t.Fatalf("spawn overridden agy failed: %v", err)
	}
	if slices.Contains(inheritedArgs, "local-glimmer/muse-glimmer-1.5-30b") {
		t.Errorf("default_model for pi should not leak when overriding --agent agy: %v", inheritedArgs)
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

func TestCLISyncFlows(t *testing.T) {
	ctx := context.Background()
	home, workDir, _, svcRoot, svcMain := setupTempEnv(t)

	// Add a feature worktree in svc.
	svcFeat := filepath.Join(svcRoot, "feat-sync")
	gitExec(t, svcMain, "worktree", "add", "-b", "feat-sync", svcFeat, "main")

	// Create a second repo under UTREE_WORK_DIR with a `.utree/` directory and custom herdr config.
	extraRoot := filepath.Join(workDir, "extra")
	extraMain := filepath.Join(extraRoot, "main")
	if err := os.MkdirAll(extraMain, 0o755); err != nil {
		t.Fatal(err)
	}
	gitExec(t, extraMain, "init", "-b", "main")
	gitExec(t, extraMain, "config", "user.name", "Test User")
	gitExec(t, extraMain, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(extraMain, "README.md"), []byte("# extra\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitExec(t, extraMain, "add", "README.md")
	gitExec(t, extraMain, "commit", "-m", "init")
	if err := os.MkdirAll(filepath.Join(extraRoot, ".utree"), 0o755); err != nil {
		t.Fatal(err)
	}
	extraCfg := `
[herdr]
argv = ["codex"]
open_changes_panel = false
name_template = "{repo}:{worktree}"
`
	if err := os.WriteFile(filepath.Join(extraRoot, ".utree", "config.toml"), []byte(extraCfg), 0o644); err != nil {
		t.Fatal(err)
	}

	// Also create global ~/.config/utree/config.toml setting a default argv for svc (which has no .utree/config.toml).
	globalUtreeDir := filepath.Join(home, ".config", "utree")
	if err := os.MkdirAll(globalUtreeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(globalUtreeDir, "config.toml"), []byte("[herdr]\nargv = [\"agy\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Register `svc` in a First Mate project (and also add `.utree/` to svc to verify realpath dedup!).
	if err := os.MkdirAll(filepath.Join(svcRoot, ".utree"), 0o755); err != nil {
		t.Fatal(err)
	}
	initApp := &App{Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}
	if err := initApp.Run(ctx, []string{"init", "sync-proj", "svc"}); err != nil {
		t.Fatalf("init sync-proj failed: %v", err)
	}

	// 1. When Herdr is NOT running (not --dry-run), `fm sync` exits 0 cleanly without opening anything.
	herdrDown := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			if args[0] == "status" {
				return nil, []byte("herdr-app not running"), errors.New("exit 1")
			}
			t.Errorf("unexpected herdr-app call when status failed: %v", args)
			return nil, nil, errors.New("unexpected")
		},
	}
	var out bytes.Buffer
	appDown := &App{Herdr: &herdr.Client{Runner: herdrDown}, Stdout: &out, Stderr: &bytes.Buffer{}}
	if err := appDown.Run(ctx, []string{"sync", "--json"}); err != nil {
		t.Fatalf("fm sync should exit 0 when Herdr is not running, got: %v", err)
	}
	var downRep SyncReport
	if err := json.Unmarshal(out.Bytes(), &downRep); err != nil {
		t.Fatalf("parse down sync JSON: %v", err)
	}
	if downRep.HerdrRunning || downRep.Opened != 0 {
		t.Fatalf("expected herdr_running=false opened=0, got %+v", downRep)
	}

	// 2. `--dry-run --json` discovers both `svc` (deduped!) and `extra`, skips already-open `svc/main`, and does not mutate Herdr.
	herdrDry := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			if args[0] == "ls" {
				b, _ := json.Marshal(herdr.ListResponse{
					Spaces: []herdr.Space{{ID: "sp-svc-main", Name: "svc--main", Folder: svcMain}},
				})
				return b, nil, nil
			}
			t.Errorf("--dry-run must not mutate Herdr: %v", args)
			return nil, nil, errors.New("unexpected mutation")
		},
	}
	out.Reset()
	appDry := &App{Herdr: &herdr.Client{Runner: herdrDry}, Stdout: &out, Stderr: &bytes.Buffer{}}
	if err := appDry.Run(ctx, []string{"sync", "--dry-run", "--json"}); err != nil {
		t.Fatalf("fm sync --dry-run failed: %v", err)
	}
	var dryRep SyncReport
	if err := json.Unmarshal(out.Bytes(), &dryRep); err != nil {
		t.Fatalf("parse dry-run sync JSON: %v", err)
	}
	if !dryRep.DryRun || dryRep.Skipped != 1 || dryRep.WouldOpen != 2 || len(dryRep.Worktrees) != 3 {
		t.Fatalf("unexpected dry-run report (expected 1 skipped, 2 would_open, 3 total): %+v", dryRep)
	}

	// 3. Live `fm sync --no-focus --json` opens `extra:main` (no changes panel, argv=["codex"])
	// and `feat-sync` (changes panel true, argv=["agy"]), with `--focus false`.
	var doCalls [][]string
	herdrLive := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			switch args[0] {
			case "status":
				return []byte(`{"layout":"first-mate"}`), nil, nil
			case "ls":
				b, _ := json.Marshal(herdr.ListResponse{
					Spaces: []herdr.Space{{ID: "sp-svc-main", Name: "svc--main", Folder: svcMain}},
				})
				return b, nil, nil
			case "do":
				doCalls = append(doCalls, args)
				return []byte(`{}`), nil, nil
			default:
				return nil, nil, errors.New("unexpected")
			}
		},
	}
	out.Reset()
	appLive := &App{Herdr: &herdr.Client{Runner: herdrLive}, Stdout: &out, Stderr: &bytes.Buffer{}}
	if err := appLive.Run(ctx, []string{"sync", "--no-focus", "--json"}); err != nil {
		t.Fatalf("fm sync live failed: %v", err)
	}
	var liveRep SyncReport
	if err := json.Unmarshal(out.Bytes(), &liveRep); err != nil {
		t.Fatalf("parse live sync JSON: %v", err)
	}
	if liveRep.Opened != 2 || liveRep.Skipped != 1 {
		t.Fatalf("expected opened=2 skipped=1, got %+v", liveRep)
	}

	// Verify exact doCalls sequence:
	// First sorted worktree is extra/main (open_changes_panel=false -> 1 space.new call).
	// Second is svc/feat-sync (open_changes_panel=true -> space.new + layout.select + layout.show).
	wantDoCalls := [][]string{
		{"do", "space.new", "--name", "extra:main", "--folder", extraMain, "--argv", `["codex"]`, "--focus", "false"},
		{"do", "space.new", "--name", "feat-sync", "--folder", svcFeat, "--argv", `["agy"]`, "--focus", "false"},
		{"do", "layout.select", "--stack", "panel-body", "--child", "changes"},
		{"do", "layout.show", "--id", "panel"},
	}
	if len(doCalls) != len(wantDoCalls) {
		t.Fatalf("doCalls count = %d, want %d:\n got: %v\nwant: %v", len(doCalls), len(wantDoCalls), doCalls, wantDoCalls)
	}
	for i := range wantDoCalls {
		if !slices.Equal(doCalls[i], wantDoCalls[i]) {
			t.Errorf("doCalls[%d] =\n  %v\nwant:\n  %v", i, doCalls[i], wantDoCalls[i])
		}
	}

	// 4. `--project sync-proj --dry-run --json` scopes ONLY to `svc` (2 worktrees, excludes `extra`).
	out.Reset()
	appScoped := &App{Herdr: &herdr.Client{Runner: herdrDry}, Stdout: &out, Stderr: &bytes.Buffer{}}
	if err := appScoped.Run(ctx, []string{"sync", "--project", "sync-proj", "--dry-run", "--json"}); err != nil {
		t.Fatalf("fm sync --project failed: %v", err)
	}
	var scopedRep SyncReport
	if err := json.Unmarshal(out.Bytes(), &scopedRep); err != nil {
		t.Fatalf("parse scoped sync JSON: %v", err)
	}
	if scopedRep.Project != "sync-proj" || len(scopedRep.Worktrees) != 2 || scopedRep.WouldOpen != 1 || scopedRep.Skipped != 1 {
		t.Fatalf("unexpected scoped sync report: %+v", scopedRep)
	}
}

func TestCLISpawnPreflightBinaryValidation(t *testing.T) {
	ctx := context.Background()
	_, _, _, repoRoot, mainWT := setupTempEnv(t)

	var out bytes.Buffer
	initApp := &App{Stdout: &out, Stderr: &bytes.Buffer{}}
	if err := initApp.Run(ctx, []string{"init", "preflight-proj", "svc"}); err != nil {
		t.Fatalf("init failed: %v", err)
	}
	var initRes project.InitResult
	_ = json.Unmarshal(out.Bytes(), &initRes)

	// Case 1: Missing `hc` binary fails BEFORE creating worktree or branch.
	appMissingHC := &App{
		HC:     &hc.Client{Runner: &mockRunner{handler: func(string, []string) ([]byte, []byte, error) { return nil, nil, errors.New("should not run") }}},
		Herdr:  &herdr.Client{Runner: &mockRunner{handler: func(string, []string) ([]byte, []byte, error) { return nil, nil, errors.New("should not run") }}},
		Stdout: &bytes.Buffer{},
		Stderr: &bytes.Buffer{},
		Getwd:  func() (string, error) { return initRes.Dir, nil },
		LookPath: func(bin string) (string, error) {
			if bin == "hc" {
				return "", exec.ErrNotFound
			}
			return "/usr/bin/" + bin, nil
		},
	}
	err := appMissingHC.Run(ctx, []string{"spawn", "--repo", "svc", "--worktree", "no-hc-wt", "--task", "test"})
	if err == nil || !strings.Contains(err.Error(), "hc") {
		t.Fatalf("expected missing hc error, got: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(repoRoot, "no-hc-wt")); !os.IsNotExist(statErr) {
		t.Errorf("worktree directory must NOT be created when hc is missing")
	}
	branches := gitExec(t, mainWT, "branch", "--list", "no-hc-wt")
	if branches != "" {
		t.Errorf("branch must NOT be created when hc is missing, got %q", branches)
	}

	// Case 2: Visible spawn with missing `herdr-app` fails BEFORE creating worktree or branch.
	appMissingHerdr := &App{
		HC:     &hc.Client{Runner: &mockRunner{handler: func(string, []string) ([]byte, []byte, error) { return nil, nil, errors.New("should not run") }}},
		Herdr:  &herdr.Client{Runner: &mockRunner{handler: func(string, []string) ([]byte, []byte, error) { return nil, nil, errors.New("should not run") }}},
		Stdout: &bytes.Buffer{},
		Stderr: &bytes.Buffer{},
		Getwd:  func() (string, error) { return initRes.Dir, nil },
		LookPath: func(bin string) (string, error) {
			if bin == "herdr-app" {
				return "", exec.ErrNotFound
			}
			return "/usr/bin/" + bin, nil
		},
	}
	err = appMissingHerdr.Run(ctx, []string{"spawn", "--repo", "svc", "--worktree", "no-herdr-wt", "--visible", "--task", "test"})
	if err == nil || !strings.Contains(err.Error(), "herdr-app") {
		t.Fatalf("expected missing herdr-app error, got: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(repoRoot, "no-herdr-wt")); !os.IsNotExist(statErr) {
		t.Errorf("worktree directory must NOT be created when visible spawn lacks herdr-app")
	}
	branches = gitExec(t, mainWT, "branch", "--list", "no-herdr-wt")
	if branches != "" {
		t.Errorf("branch must NOT be created when visible spawn lacks herdr-app, got %q", branches)
	}

	// Case 3: Hidden spawn (`--hidden`) succeeds even when `herdr-app` is missing (only `hc` is required).
	hcOK := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			return []byte(`{"address":"t7s","name":"svc-hidden-ok","state":"live"}`), nil, nil
		},
	}
	out.Reset()
	appHiddenOK := &App{
		HC:     &hc.Client{Runner: hcOK},
		Herdr:  &herdr.Client{Runner: &mockRunner{handler: func(string, []string) ([]byte, []byte, error) { return nil, nil, errors.New("should not run") }}},
		Stdout: &out,
		Stderr: &bytes.Buffer{},
		Getwd:  func() (string, error) { return initRes.Dir, nil },
		Getenv: func(string) string { return "" },
		LookPath: func(bin string) (string, error) {
			if bin == "herdr-app" {
				return "", exec.ErrNotFound
			}
			return "/usr/bin/" + bin, nil
		},
	}
	if err := appHiddenOK.Run(ctx, []string{"spawn", "--repo", "svc", "--worktree", "hidden-ok", "--hidden", "--task", "test"}); err != nil {
		t.Fatalf("expected --hidden spawn to succeed without herdr-app, got: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(repoRoot, "hidden-ok")); statErr != nil {
		t.Errorf("expected worktree hidden-ok to be created: %v", statErr)
	}
}

func TestCLINameDiffersFromSlugAcrossCommands(t *testing.T) {
	ctx := context.Background()
	_, _, projectsDir, repoRoot, _ := setupTempEnv(t)

	// Create project with slug="first-mate-lab" and [project] name="devxp".
	projDir := filepath.Join(projectsDir, "first-mate-lab")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tomlContent := "[project]\nname = \"devxp\"\nshow_worktree_spaces = true\ndefault_agent = \"agy\"\ncontroller_template = \"first-mate\"\n\n[repos]\nsvc = \"" + repoRoot + "\"\n"
	if err := os.WriteFile(filepath.Join(projDir, "project.toml"), []byte(tomlContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. `fm open devxp` (resolved by configured name) creates space `fm:devxp`, terminal `fm-devxp`, label `project=devxp`.
	var openRunArgs []string
	var openSpaceArgs []string
	herdrOpenLS := 0
	hcOpen := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			switch args[0] {
			case "ls":
				if slices.Contains(args, "--label") {
					t.Errorf("fm open hc ls must not filter only by slug: %v", args)
				}
				return []byte(`{"terminals":[]}`), nil, nil
			case "run":
				openRunArgs = args
				return []byte(`{"address":"t1q","name":"fm-devxp","state":"live"}`), nil, nil
			default:
				return nil, nil, errors.New("unexpected hc call")
			}
		},
	}
	herdrOpen := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			if args[0] == "ls" {
				herdrOpenLS++
				if herdrOpenLS == 1 {
					return []byte(`{"spaces":[]}`), nil, nil
				}
				b, _ := json.Marshal(herdr.ListResponse{
					Spaces: []herdr.Space{{
						ID:     "sp-devxp",
						Name:   "fm:devxp",
						Folder: projDir,
						Tabs: []herdr.Tab{
							{ID: "tb-1", Name: "1", Terminals: []herdr.TabTerminal{{Terminal: "t-sh"}}},
							{ID: "adopt:tb:t1q", Name: "2", Terminals: []herdr.TabTerminal{{Terminal: "t1q"}}},
						},
					}},
				})
				return b, nil, nil
			}
			if len(args) >= 2 && args[1] == "space.new" {
				openSpaceArgs = args
			}
			return []byte(`{}`), nil, nil
		},
	}
	var out bytes.Buffer
	appOpen := &App{
		HC: &hc.Client{Runner: hcOpen},
		Herdr: &herdr.Client{
			Runner:       herdrOpen,
			PollAttempts: 2,
			PollInterval: time.Millisecond,
			Sleep:        func(context.Context, time.Duration) error { return nil },
		},
		Stdout: &out,
		Stderr: &bytes.Buffer{},
	}
	if err := appOpen.Run(ctx, []string{"open", "devxp"}); err != nil {
		t.Fatalf("fm open devxp failed: %v", err)
	}
	if !slices.Contains(openSpaceArgs, "fm:devxp") {
		t.Errorf("expected space name fm:devxp, got %v", openSpaceArgs)
	}
	for _, req := range []string{"--name", "fm-devxp", "project=devxp", "role=first-mate"} {
		if !slices.Contains(openRunArgs, req) {
			t.Errorf("fm open hc run missing %q: %v", req, openRunArgs)
		}
	}

	// 2. `fm spawn --project devxp ...` labels worker with `project=devxp`.
	var spawnRunArgs []string
	hcSpawn := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			spawnRunArgs = args
			return []byte(`{"address":"t2s","name":"svc-ren","state":"live"}`), nil, nil
		},
	}
	out.Reset()
	appSpawn := &App{
		HC:     &hc.Client{Runner: hcSpawn},
		Herdr:  &herdr.Client{Runner: &mockRunner{handler: func(string, []string) ([]byte, []byte, error) { return []byte(`{"spaces":[]}`), nil, nil }}},
		Stdout: &out,
		Stderr: &bytes.Buffer{},
		Getenv: func(string) string { return "" },
	}
	if err := appSpawn.Run(ctx, []string{"spawn", "--project", "devxp", "--repo", "svc", "--worktree", "ren", "--hidden", "--task", "rename task"}); err != nil {
		t.Fatalf("fm spawn --project devxp failed: %v", err)
	}
	if !slices.Contains(spawnRunArgs, "project=devxp") {
		t.Errorf("expected spawn hc run to use project=devxp label: %v", spawnRunArgs)
	}
	var spawnRes SpawnResult
	_ = json.Unmarshal(out.Bytes(), &spawnRes)
	if spawnRes.Project != "devxp" {
		t.Errorf("spawnRes.Project = %q, want devxp", spawnRes.Project)
	}

	// 3. `fm status devxp --json` fetches live terminals without --label filter and matches BOTH name ("devxp") and slug ("first-mate-lab").
	hcStatus := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			switch args[0] {
			case "ls":
				if slices.Contains(args, "--label") || slices.Contains(args, "--all") {
					t.Errorf("fm status should call hc ls --json without --label or --all: %v", args)
				}
				return []byte(`{"terminals":[{"address":"t1q","name":"fm-devxp","state":"live","status":"working"},{"address":"t2s","name":"svc-ren","state":"live","status":"idle"},{"address":"t3s","name":"other-wt","state":"live","status":"idle"}]}`), nil, nil
			case "get":
				switch args[1] {
				case "t1q":
					return []byte(`{"address":"t1q","name":"fm-devxp","state":"live","status":{"state":"working"},"labels":{"project":"devxp","role":"first-mate"}}`), nil, nil
				case "t2s":
					return []byte(`{"address":"t2s","name":"svc-ren","state":"live","status":{"state":"idle"},"labels":{"project":"first-mate-lab","role":"worker","repo":"svc","worktree":"ren"}}`), nil, nil
				case "t3s":
					return []byte(`{"address":"t3s","name":"other-wt","state":"live","status":{"state":"idle"},"labels":{"project":"other-proj","role":"worker"}}`), nil, nil
				}
			}
			return nil, nil, errors.New("unexpected hc call")
		},
	}
	out.Reset()
	appStatus := &App{HC: &hc.Client{Runner: hcStatus}, Stdout: &out, Stderr: &bytes.Buffer{}}
	if err := appStatus.Run(ctx, []string{"status", "devxp", "--json"}); err != nil {
		t.Fatalf("fm status devxp --json failed: %v", err)
	}
	var stRep StatusReport
	if err := json.Unmarshal(out.Bytes(), &stRep); err != nil {
		t.Fatalf("parse status JSON: %v", err)
	}
	if stRep.Project != "devxp" || stRep.Slug != "first-mate-lab" || len(stRep.Terminals) != 2 {
		t.Fatalf("expected 2 matching terminals (devxp + first-mate-lab), got %+v", stRep)
	}

	// 4. `fm remove --project devxp --repo svc --worktree ren` fetches live terminals via ListWithLabels(ctx, false)
	// and kills+removes terminals labeled either project=devxp or project=first-mate-lab.
	var killed, removed []string
	hcRem := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			switch args[0] {
			case "ls":
				if slices.Contains(args, "--all") || slices.Contains(args, "--label") {
					t.Errorf("fm remove should call hc ls --json (live terminals, no --label): %v", args)
				}
				return []byte(`{"terminals":[{"address":"t2s","state":"live","cwd":"/unrelated-a"},{"address":"t4s","state":"live","cwd":"/unrelated-b"}]}`), nil, nil
			case "get":
				switch args[1] {
				case "t2s":
					return []byte(`{"address":"t2s","state":"live","cwd":"/unrelated-a","labels":{"project":"devxp","repo":"svc","worktree":"ren"}}`), nil, nil
				case "t4s":
					return []byte(`{"address":"t4s","state":"live","cwd":"/unrelated-b","labels":{"project":"first-mate-lab","repo":"svc","worktree":"ren"}}`), nil, nil
				}
			case "kill":
				killed = append(killed, args[len(args)-1])
				return []byte(`{}`), nil, nil
			case "rm":
				removed = append(removed, args[len(args)-1])
				return []byte(`{}`), nil, nil
			}
			return nil, nil, errors.New("unexpected hc call")
		},
	}
	out.Reset()
	appRem := &App{
		HC:     &hc.Client{Runner: hcRem},
		Herdr:  &herdr.Client{Runner: &mockRunner{handler: func(string, []string) ([]byte, []byte, error) { return []byte(`{"spaces":[]}`), nil, nil }}},
		Stdout: &out,
		Stderr: &bytes.Buffer{},
	}
	if err := appRem.Run(ctx, []string{"remove", "--project", "devxp", "--repo", "svc", "--worktree", "ren"}); err != nil {
		t.Fatalf("fm remove --project devxp failed: %v", err)
	}
	if !slices.Equal(killed, []string{"t2s", "t4s"}) || !slices.Equal(removed, []string{"t2s", "t4s"}) {
		t.Errorf("expected both devxp and first-mate-lab terminals killed+removed, got killed=%v removed=%v", killed, removed)
	}
}

func TestCLISpawnCodexModelForwardingAndInheritance(t *testing.T) {
	ctx := context.Background()
	setupTempEnv(t)

	herdrHidden := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			t.Errorf("herdr-app must not be called when --hidden is set: %v", args)
			return nil, nil, errors.New("unexpected herdr call")
		},
	}

	// 1. Project without default_model: explicit --agent codex --model <model> and without --model.
	var baseInitOut bytes.Buffer
	initApp := &App{Stdout: &baseInitOut, Stderr: &bytes.Buffer{}}
	if err := initApp.Run(ctx, []string{"init", "base-lab", "svc"}); err != nil {
		t.Fatalf("init base-lab failed: %v", err)
	}
	var baseInit project.InitResult
	if err := json.Unmarshal(baseInitOut.Bytes(), &baseInit); err != nil {
		t.Fatalf("decode base-lab init: %v", err)
	}

	var runArgs []string
	hcMock := &mockRunner{
		handler: func(_ string, args []string) ([]byte, []byte, error) {
			if args[0] != "run" {
				return nil, nil, errors.New("unexpected hc call: " + args[0])
			}
			runArgs = args
			return []byte(`{"address":"t1c","name":"svc-wt","state":"live"}`), nil, nil
		},
	}

	var out bytes.Buffer
	baseApp := &App{
		HC:     &hc.Client{Runner: hcMock},
		Herdr:  &herdr.Client{Runner: herdrHidden},
		Stdout: &out,
		Stderr: &bytes.Buffer{},
		Getwd:  func() (string, error) { return baseInit.Dir, nil },
		Getenv: func(k string) string {
			if k == "HC_TERMINAL_ID" {
				return "t2d"
			}
			return ""
		},
	}

	// 1a. fm spawn --agent codex --model gpt-6.3-astra
	if err := baseApp.Run(ctx, []string{"spawn", "--repo", "svc", "--worktree", "codex-with-model", "--agent", "codex", "--model", "gpt-6.3-astra", "--hidden", "--task", "review changes"}); err != nil {
		t.Fatalf("spawn codex with --model failed: %v", err)
	}
	var res SpawnResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("decode codex --model spawn JSON: %v", err)
	}
	if res.Agent != "codex" || res.Model != "gpt-6.3-astra" || res.FirstMessage == nil || !res.FirstMessage.Sent {
		t.Fatalf("unexpected codex --model spawn result: %+v", res)
	}
	for _, req := range []string{"agent=codex", "model=gpt-6.3-astra"} {
		if !slices.Contains(runArgs, req) {
			t.Errorf("codex --model hc run args missing label %q: %v", req, runArgs)
		}
	}
	sepIdx := slices.Index(runArgs, "--")
	if sepIdx < 0 || sepIdx+7 != len(runArgs) {
		t.Fatalf("expected '-- codex --no-daemon --model gpt-6.3-astra -- <prompt>' tail in hc run args: %v", runArgs)
	}
	wantTail := []string{"--", "codex", "--no-daemon", "--model", "gpt-6.3-astra", "--"}
	if !slices.Equal(runArgs[sepIdx:sepIdx+6], wantTail) {
		t.Errorf("codex --model argv prefix = %v, want %v", runArgs[sepIdx:sepIdx+6], wantTail)
	}
	promptArg := runArgs[len(runArgs)-1]
	if !strings.Contains(promptArg, "scoped worker agent") || !strings.Contains(promptArg, "review changes") || !strings.Contains(promptArg, "hc send t2d") {
		t.Errorf("codex --model prompt missing expected content:\n%s", promptArg)
	}

	// 1b. fm spawn --agent codex without --model
	out.Reset()
	runArgs = nil
	if err := baseApp.Run(ctx, []string{"spawn", "--repo", "svc", "--worktree", "codex-no-model", "--agent", "codex", "--hidden", "--task", "audit repo"}); err != nil {
		t.Fatalf("spawn codex without --model failed: %v", err)
	}
	res = SpawnResult{}
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("decode codex no-model spawn JSON: %v", err)
	}
	if res.Agent != "codex" || res.Model != "" || res.FirstMessage == nil || !res.FirstMessage.Sent {
		t.Fatalf("unexpected codex no-model spawn result: %+v", res)
	}
	if slices.Contains(runArgs, "--model") {
		t.Errorf("codex spawn without --model must not pass --model: %v", runArgs)
	}
	for _, a := range runArgs {
		if strings.HasPrefix(a, "model=") {
			t.Errorf("codex spawn without --model must not set model= label: %v", runArgs)
		}
	}
	sepIdx = slices.Index(runArgs, "--")
	if sepIdx < 0 || sepIdx+5 != len(runArgs) {
		t.Fatalf("expected '-- codex --no-daemon -- <prompt>' tail in hc run args: %v", runArgs)
	}
	wantNoModelTail := []string{"--", "codex", "--no-daemon", "--"}
	if !slices.Equal(runArgs[sepIdx:sepIdx+4], wantNoModelTail) {
		t.Errorf("codex no-model argv prefix = %v, want %v", runArgs[sepIdx:sepIdx+4], wantNoModelTail)
	}
	promptArg = runArgs[len(runArgs)-1]
	if !strings.Contains(promptArg, "scoped worker agent") || !strings.Contains(promptArg, "audit repo") || !strings.Contains(promptArg, "hc send t2d") {
		t.Errorf("codex no-model prompt missing expected content:\n%s", promptArg)
	}

	// 2. Project with default_agent=codex + default_model=gpt-6.3-astra
	var codexInitOut bytes.Buffer
	codexInitApp := &App{Stdout: &codexInitOut, Stderr: &bytes.Buffer{}}
	if err := codexInitApp.Run(ctx, []string{"init", "codex-lab", "svc", "--default-agent", "codex", "--default-model", "gpt-6.3-astra"}); err != nil {
		t.Fatalf("init codex-lab failed: %v", err)
	}
	var codexInit project.InitResult
	if err := json.Unmarshal(codexInitOut.Bytes(), &codexInit); err != nil {
		t.Fatalf("decode codex-lab init: %v", err)
	}

	codexApp := &App{
		HC:     &hc.Client{Runner: hcMock},
		Herdr:  &herdr.Client{Runner: herdrHidden},
		Stdout: &out,
		Stderr: &bytes.Buffer{},
		Getwd:  func() (string, error) { return codexInit.Dir, nil },
		Getenv: func(string) string { return "" },
	}

	// 2a. Inherits default_agent=codex and default_model when neither flag is passed.
	out.Reset()
	runArgs = nil
	if err := codexApp.Run(ctx, []string{"spawn", "--repo", "svc", "--worktree", "codex-inherit", "--hidden", "--task", "inherit codex model"}); err != nil {
		t.Fatalf("spawn inherited codex failed: %v", err)
	}
	res = SpawnResult{}
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("decode inherited codex JSON: %v", err)
	}
	if res.Agent != "codex" || res.Model != "gpt-6.3-astra" || res.FirstMessage == nil || !res.FirstMessage.Sent {
		t.Fatalf("unexpected inherited codex result: %+v", res)
	}
	sepIdx = slices.Index(runArgs, "--")
	if sepIdx < 0 || sepIdx+7 != len(runArgs) || !slices.Equal(runArgs[sepIdx:sepIdx+6], wantTail) {
		t.Errorf("expected inherited codex argv with --model gpt-6.3-astra, got: %v", runArgs)
	}
	if !slices.Contains(runArgs, "model=gpt-6.3-astra") {
		t.Errorf("expected model=gpt-6.3-astra label: %v", runArgs)
	}

	// 2b. Explicit --agent codex (matching default_agent) without --model still inherits default_model.
	out.Reset()
	runArgs = nil
	if err := codexApp.Run(ctx, []string{"spawn", "--repo", "svc", "--worktree", "codex-same-agent", "--agent", "codex", "--hidden", "--task", "same agent inherit"}); err != nil {
		t.Fatalf("spawn explicit --agent codex failed: %v", err)
	}
	res = SpawnResult{}
	_ = json.Unmarshal(out.Bytes(), &res)
	if res.Agent != "codex" || res.Model != "gpt-6.3-astra" || !slices.Contains(runArgs, "--model") {
		t.Errorf("expected --agent codex matching default_agent to inherit default_model: res=%+v args=%v", res, runArgs)
	}

	// 2c. Explicit --model overrides default_model.
	out.Reset()
	runArgs = nil
	if err := codexApp.Run(ctx, []string{"spawn", "--repo", "svc", "--worktree", "codex-override-model", "--model", "gpt-5.4-mini", "--hidden", "--task", "override model"}); err != nil {
		t.Fatalf("spawn codex override model failed: %v", err)
	}
	res = SpawnResult{}
	_ = json.Unmarshal(out.Bytes(), &res)
	if res.Model != "gpt-5.4-mini" || !slices.Contains(runArgs, "gpt-5.4-mini") || !slices.Contains(runArgs, "model=gpt-5.4-mini") {
		t.Errorf("expected overridden model gpt-5.4-mini: res=%+v args=%v", res, runArgs)
	}
	if slices.Contains(runArgs, "gpt-6.3-astra") {
		t.Errorf("overridden model should not contain default_model: %v", runArgs)
	}

	// 2d. Overriding --agent to pi or agy does NOT leak codex's default_model.
	for _, tc := range []struct {
		wt    string
		agent string
	}{
		{wt: "override-to-pi", agent: "pi"},
		{wt: "override-to-agy", agent: "agy"},
	} {
		out.Reset()
		runArgs = nil
		if err := codexApp.Run(ctx, []string{"spawn", "--repo", "svc", "--worktree", tc.wt, "--agent", tc.agent, "--hidden", "--task", "override agent"}); err != nil {
			t.Fatalf("spawn overridden --agent %s failed: %v", tc.agent, err)
		}
		res = SpawnResult{}
		_ = json.Unmarshal(out.Bytes(), &res)
		if res.Agent != tc.agent || res.Model != "" {
			t.Errorf("expected agent=%s with empty model, got: %+v", tc.agent, res)
		}
		if slices.Contains(runArgs, "gpt-6.3-astra") || slices.Contains(runArgs, "--model") || slices.Contains(runArgs, "model=gpt-6.3-astra") {
			t.Errorf("codex default_model leaked into --agent %s args: %v", tc.agent, runArgs)
		}
	}
}
