package herdr

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

type fakeRunner struct {
	calls   [][]string
	handler func(args []string) ([]byte, []byte, error)
}

func (f *fakeRunner) Run(_ context.Context, _ string, args ...string) ([]byte, []byte, error) {
	cp := append([]string(nil), args...)
	f.calls = append(f.calls, cp)
	return f.handler(cp)
}

func TestFindOrCreateSpaceMatchesRealpathAndClosesPlaceholderWhenReady(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	realDir := filepath.Join(tmp, "real-proj")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(tmp, "link-proj")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}

	// 1. Existing space matches via realpath even when symlink path is passed.
	frExisting := &fakeRunner{
		handler: func(args []string) ([]byte, []byte, error) {
			if args[0] == "ls" {
				b, _ := json.Marshal(ListResponse{
					Spaces: []Space{{
						ID:     "sp-existing",
						Name:   "fm:demo",
						Folder: realDir,
					}},
				})
				return b, nil, nil
			}
			return []byte(`{}`), nil, nil
		},
	}
	cExisting := &Client{Runner: frExisting}
	sp, created, placeholder, err := cExisting.FindOrCreateSpace(ctx, "fm:demo", linkDir, true)
	if err != nil {
		t.Fatalf("FindOrCreateSpace existing: %v", err)
	}
	if created || sp.ID != "sp-existing" || placeholder != "" {
		t.Fatalf("unexpected existing result: sp=%+v created=%v placeholder=%q", sp, created, placeholder)
	}
	// Verify space.select was called when focus=true.
	if len(frExisting.calls) != 2 || !reflect.DeepEqual(frExisting.calls[1], []string{"do", "space.select", "--id", "sp-existing"}) {
		t.Errorf("expected space.select call, got %v", frExisting.calls)
	}

	// 2. Creating a new space captures placeholder tab and only closes once terminal appears AND >=2 tabs exist.
	lsCount := 0
	var closedTabArgs []string
	frNew := &fakeRunner{
		handler: func(args []string) ([]byte, []byte, error) {
			if args[0] == "ls" {
				lsCount++
				switch lsCount {
				case 1:
					// Initial lookup: space does not exist yet.
					return []byte(`{"spaces":[]}`), nil, nil
				case 2:
					// After space.new: space exists with 1 placeholder tab.
					b, _ := json.Marshal(ListResponse{
						Spaces: []Space{{
							ID:     "sp-new",
							Name:   "fm:demo",
							Folder: realDir,
							Tabs: []Tab{{
								ID:        "tb-placeholder",
								Name:      "1",
								Terminals: []TabTerminal{{Terminal: "t-shell"}},
							}},
						}},
					})
					return b, nil, nil
				case 3:
					// First placeholder-close poll: still only 1 tab -> must NOT close!
					b, _ := json.Marshal(ListResponse{
						Spaces: []Space{{
							ID:     "sp-new",
							Name:   "fm:demo",
							Folder: realDir,
							Tabs: []Tab{{
								ID:        "tb-placeholder",
								Name:      "1",
								Terminals: []TabTerminal{{Terminal: "t-shell"}},
							}},
						}},
					})
					return b, nil, nil
				default:
					// Second poll: agent terminal t1q adopted in tab 2 -> >=2 tabs -> close placeholder!
					b, _ := json.Marshal(ListResponse{
						Spaces: []Space{{
							ID:     "sp-new",
							Name:   "fm:demo",
							Folder: realDir,
							Tabs: []Tab{
								{
									ID:        "tb-placeholder",
									Name:      "1",
									Terminals: []TabTerminal{{Terminal: "t-shell"}},
								},
								{
									ID:        "adopt:tb:t1q",
									Name:      "2",
									Terminals: []TabTerminal{{Terminal: "t1q"}},
								},
							},
						}},
					})
					return b, nil, nil
				}
			}
			if len(args) >= 2 && args[0] == "do" && args[1] == "tab.close" {
				closedTabArgs = args
			}
			return []byte(`{}`), nil, nil
		},
	}

	cNew := &Client{
		Runner:       frNew,
		PollAttempts: 5,
		PollInterval: time.Millisecond,
		Sleep:        func(context.Context, time.Duration) error { return nil },
	}
	sp2, created2, placeholder2, err := cNew.FindOrCreateSpace(ctx, "fm:demo", realDir, false)
	if err != nil {
		t.Fatalf("FindOrCreateSpace new: %v", err)
	}
	if !created2 || sp2.ID != "sp-new" || placeholder2 != "tb-placeholder" {
		t.Fatalf("unexpected new space result: sp=%+v created=%v placeholder=%q", sp2, created2, placeholder2)
	}

	closed, err := cNew.ClosePlaceholderTabWhenReady(ctx, sp2.ID, "t1q", placeholder2)
	if err != nil || !closed {
		t.Fatalf("ClosePlaceholderTabWhenReady expected closed=true, err=nil; got closed=%v err=%v", closed, err)
	}
	wantClose := []string{"do", "tab.close", "--id", "tb-placeholder", "--confirmed", "true"}
	if !reflect.DeepEqual(closedTabArgs, wantClose) {
		t.Errorf("tab.close args = %v, want %v", closedTabArgs, wantClose)
	}
}

func TestClosePlaceholderRefusesWhenOnlyOneTab(t *testing.T) {
	ctx := context.Background()
	tabCloseCalled := false
	fr := &fakeRunner{
		handler: func(args []string) ([]byte, []byte, error) {
			if args[0] == "ls" {
				return []byte(`{"spaces":[{"id":"sp1","name":"wt","folder":"/tmp/wt","tabs":[{"id":"tb1","name":"1","terminals":[{"terminal":"t1"}]}]}]}`), nil, nil
			}
			if len(args) >= 2 && args[0] == "do" && args[1] == "tab.close" {
				tabCloseCalled = true
			}
			return []byte(`{}`), nil, nil
		},
	}
	c := &Client{
		Runner:       fr,
		PollAttempts: 2,
		PollInterval: time.Millisecond,
		Sleep:        func(context.Context, time.Duration) error { return nil },
	}
	closed, err := c.ClosePlaceholderTabWhenReady(ctx, "sp1", "t1", "tb1")
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if closed || tabCloseCalled {
		t.Fatalf("must not close placeholder when <2 tabs or terminal in placeholder tab")
	}
}

func TestCloseSpaceByFolder(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	var closeArgs []string
	fr := &fakeRunner{
		handler: func(args []string) ([]byte, []byte, error) {
			if args[0] == "ls" {
				b, _ := json.Marshal(ListResponse{
					Spaces: []Space{{ID: "sp-target", Name: "feat", Folder: dir}},
				})
				return b, nil, nil
			}
			closeArgs = args
			return []byte(`{}`), nil, nil
		},
	}
	c := &Client{Runner: fr}
	closedID, err := c.CloseSpaceByFolder(ctx, dir)
	if err != nil {
		t.Fatalf("CloseSpaceByFolder error: %v", err)
	}
	if closedID != "sp-target" {
		t.Errorf("closedID = %q, want sp-target", closedID)
	}
	want := []string{"do", "space.close", "--id", "sp-target", "--confirmed", "true"}
	if !reflect.DeepEqual(closeArgs, want) {
		t.Errorf("space.close args = %v, want %v", closeArgs, want)
	}
}

func TestStatusAndOpenSpace(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	fr := &fakeRunner{
		handler: func(args []string) ([]byte, []byte, error) {
			return []byte(`{}`), nil, nil
		},
	}
	c := &Client{Runner: fr}

	if err := c.Status(ctx); err != nil {
		t.Fatalf("Status error: %v", err)
	}
	if !reflect.DeepEqual(fr.calls[0], []string{"status"}) {
		t.Errorf("Status args = %v, want [status]", fr.calls[0])
	}

	fr.calls = nil
	if err := c.OpenSpace(ctx, OpenSpaceOptions{
		Name:             "svc--main",
		Folder:           dir,
		Argv:             []string{"agy"},
		NoFocus:          true,
		OpenChangesPanel: true,
	}); err != nil {
		t.Fatalf("OpenSpace error: %v", err)
	}
	wantCalls := [][]string{
		{"do", "space.new", "--name", "svc--main", "--folder", dir, "--argv", `["agy"]`, "--focus", "false"},
		{"do", "layout.select", "--stack", "panel-body", "--child", "changes"},
		{"do", "layout.show", "--id", "panel"},
	}
	if !reflect.DeepEqual(fr.calls, wantCalls) {
		t.Errorf("OpenSpace calls mismatch:\n got: %v\nwant: %v", fr.calls, wantCalls)
	}

	// OpenChangesPanel=false skips layout.select and layout.show.
	fr.calls = nil
	if err := c.OpenSpace(ctx, OpenSpaceOptions{
		Name:             "feat",
		Folder:           dir,
		OpenChangesPanel: false,
	}); err != nil {
		t.Fatalf("OpenSpace without panel error: %v", err)
	}
	wantNoPanel := [][]string{
		{"do", "space.new", "--name", "feat", "--folder", dir},
	}
	if !reflect.DeepEqual(fr.calls, wantNoPanel) {
		t.Errorf("OpenSpace(no panel) calls mismatch:\n got: %v\nwant: %v", fr.calls, wantNoPanel)
	}
}
