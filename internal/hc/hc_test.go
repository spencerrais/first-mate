package hc

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

type fakeCall struct {
	name string
	args []string
}

type fakeRunner struct {
	calls   []fakeCall
	handler func(name string, args []string) ([]byte, []byte, error)
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
	cp := append([]string(nil), args...)
	f.calls = append(f.calls, fakeCall{name: name, args: cp})
	return f.handler(name, cp)
}

func TestRunBuildsExpectedArgs(t *testing.T) {
	ctx := context.Background()
	fr := &fakeRunner{
		handler: func(name string, args []string) ([]byte, []byte, error) {
			return []byte(`{"address":"t1q","name":"fm-demo","state":"live"}`), nil, nil
		},
	}
	c := &Client{Runner: fr}

	term, err := c.Run(ctx, RunOptions{
		BG:       true,
		NoParent: true,
		Keep:     true,
		Cwd:      "/tmp/demo",
		Name:     "fm-demo",
		Labels:   []string{"project=demo", "role=first-mate", "herdr.space=sp1"},
		Argv:     []string{"agy", "--add-dir", "/tmp/repo", "-i", "hello"},
	})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if term.Address != "t1q" {
		t.Errorf("address = %q, want t1q", term.Address)
	}
	wantArgs := []string{
		"run", "--bg", "--json", "--no-parent", "--keep",
		"--cwd", "/tmp/demo", "--name", "fm-demo",
		"--label", "project=demo", "--label", "role=first-mate", "--label", "herdr.space=sp1",
		"--", "agy", "--add-dir", "/tmp/repo", "-i", "hello",
	}
	if !reflect.DeepEqual(fr.calls[0].args, wantArgs) {
		t.Errorf("args mismatch:\n got: %v\nwant: %v", fr.calls[0].args, wantArgs)
	}
}

func TestListWithLabelsHydratesViaGetAndParsesStatusVariants(t *testing.T) {
	ctx := context.Background()
	fr := &fakeRunner{
		handler: func(name string, args []string) ([]byte, []byte, error) {
			if len(args) > 0 && args[0] == "ls" {
				return []byte(`{"hidden_finished":1,"terminals":[{"address":"t1q","agent":"antigravity","cwd":"/proj","name":"fm-demo","state":"live","status":"working","where":"fm:demo / 1"},{"address":"t1s","agent":"antigravity","cwd":"/wt","name":"repo-wt","parent":"t1q","state":"live","status":"blocked"}]}`), nil, nil
			}
			if len(args) >= 2 && args[0] == "get" && args[1] == "t1q" {
				return []byte(`{"address":"t1q","cwd":"/proj","name":"fm-demo","state":"live","status":{"state":"working","app":"antigravity"},"labels":{"project":"demo","role":"first-mate"}}`), nil, nil
			}
			if len(args) >= 2 && args[0] == "get" && args[1] == "t1s" {
				return []byte(`{"address":"t1s","cwd":"/wt","name":"repo-wt","parent":"t1q","state":"live","status":{"state":"blocked","kind":"permission","msg":"Trust this folder?"},"labels":{"project":"demo","role":"worker","repo":"app","worktree":"wt"}}`), nil, nil
			}
			return nil, nil, errors.New("unexpected call")
		},
	}
	c := &Client{Runner: fr}

	terms, err := c.ListWithLabels(ctx, false, "project=demo")
	if err != nil {
		t.Fatalf("ListWithLabels failed: %v", err)
	}
	if len(terms) != 2 {
		t.Fatalf("expected 2 terminals, got %d", len(terms))
	}
	if terms[0].Labels["role"] != "first-mate" || terms[0].Status.StateString() != "working" {
		t.Errorf("unexpected first terminal: %+v", terms[0])
	}
	if terms[1].Labels["worktree"] != "wt" || terms[1].Status.StateString() != "blocked" || terms[1].Status.Msg != "Trust this folder?" {
		t.Errorf("unexpected second terminal: %+v", terms[1])
	}
}

func TestEnsureFirstMessageSentRetryAndBlockedGuard(t *testing.T) {
	ctx := context.Background()
	noSleep := func(context.Context, time.Duration) error { return nil }

	// Case 1: Retries send and succeeds on 2nd attempt.
	sendAttempts := 0
	fr := &fakeRunner{
		handler: func(name string, args []string) ([]byte, []byte, error) {
			if args[0] == "get" {
				return []byte(`{"address":"t2","state":"live","status":{"state":"idle"}}`), nil, nil
			}
			if args[0] == "send" {
				sendAttempts++
				if sendAttempts == 1 {
					return nil, []byte("not ready"), errors.New("exit 1")
				}
				return []byte(`{"started":true,"turn":1}`), nil, nil
			}
			return nil, nil, errors.New("unexpected")
		},
	}
	c := &Client{Runner: fr, RetryAttempts: 4, RetryDelay: time.Millisecond, Sleep: noSleep}
	reason := "not ready"
	fm := c.EnsureFirstMessageSent(ctx, &Terminal{
		Address:      "t2",
		FirstMessage: &FirstMessage{Sent: false, Reason: &reason},
	}, "do the work")
	if !fm.Sent || sendAttempts != 2 {
		t.Fatalf("expected sent=true after 2 attempts, got fm=%+v attempts=%d", fm, sendAttempts)
	}

	// Case 2: Blocked terminal stops immediately without sending.
	sendCalled := false
	frBlocked := &fakeRunner{
		handler: func(name string, args []string) ([]byte, []byte, error) {
			if args[0] == "get" {
				return []byte(`{"address":"t3","state":"live","status":{"state":"blocked","msg":"Trust folder?"}}`), nil, nil
			}
			if args[0] == "send" {
				sendCalled = true
			}
			return nil, nil, errors.New("should not send")
		},
	}
	cBlocked := &Client{Runner: frBlocked, RetryAttempts: 3, RetryDelay: time.Millisecond, Sleep: noSleep}
	fmBlocked := cBlocked.EnsureFirstMessageSent(ctx, &Terminal{
		Address:      "t3",
		FirstMessage: &FirstMessage{Sent: false},
	}, "do the work")
	if fmBlocked.Sent || sendCalled {
		t.Fatalf("must not send to blocked terminal: fm=%+v sendCalled=%v", fmBlocked, sendCalled)
	}
}

func TestSanitizeName(t *testing.T) {
	cases := map[string]string{
		"fm-first-mate-lab":    "fm-first-mate-lab",
		"My_Repo/Feat.Branch!": "my_repo-feat-branch",
		"---":                  "fm",
		"a-very-long-terminal-name-exceeding-32-characters-total": "a-very-long-terminal-name-exceed",
	}
	for in, want := range cases {
		if got := SanitizeName(in); got != want {
			t.Errorf("SanitizeName(%q) = %q, want %q", in, got, want)
		}
	}
}
