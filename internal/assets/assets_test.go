package assets

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTemplateBody(t *testing.T) {
	for _, name := range []string{"first-mate", "worker-agy", "worker-codex", "worker-pi"} {
		body, err := TemplateBody(name)
		if err != nil {
			t.Fatalf("TemplateBody(%q) error: %v", name, err)
		}
		if strings.HasPrefix(body, "---") {
			t.Errorf("TemplateBody(%q) did not strip frontmatter: %q", name, body[:min(40, len(body))])
		}
		if len(body) < 40 {
			t.Errorf("TemplateBody(%q) unexpectedly short: %q", name, body)
		}
		if name == "first-mate" {
			for _, want := range []string{
				"Delegate all code/file edits and agent-driven reviews inside member repos to visible workers",
				"codex exec",
				"pi -p",
				"pi --list-models",
			} {
				if !strings.Contains(body, want) {
					t.Errorf("TemplateBody(%q) missing %q", name, want)
				}
			}
		}
	}
}

func TestInstallDryRunForceAndIdempotency(t *testing.T) {
	tmp := t.TempDir()
	xdg := filepath.Join(tmp, "xdg")
	herdrHome := filepath.Join(tmp, "herdr-app")

	// 1. Dry-run creates nothing.
	dryReport, err := Install(InstallOptions{
		DryRun:        true,
		XDGConfigHome: xdg,
		HerdrAppHome:  herdrHome,
	})
	if err != nil {
		t.Fatalf("dry-run install failed: %v", err)
	}
	if len(dryReport.Files) != 7 {
		t.Fatalf("expected 7 embedded assets, got %d: %+v", len(dryReport.Files), dryReport.Files)
	}
	for _, f := range dryReport.Files {
		if f.Status != "would_install" {
			t.Errorf("expected would_install for %s, got %s", f.Asset, f.Status)
		}
		if _, err := os.Stat(f.Dest); !os.IsNotExist(err) {
			t.Errorf("dry-run should not have created %s", f.Dest)
		}
	}

	// 2. Real install creates all expected files.
	report, err := Install(InstallOptions{
		XDGConfigHome: xdg,
		HerdrAppHome:  herdrHome,
	})
	if err != nil {
		t.Fatalf("install failed: %v", err)
	}
	expectedDests := []string{
		filepath.Join(xdg, "herdr-core", "templates", "first-mate.md"),
		filepath.Join(xdg, "herdr-core", "templates", "worker-agy.md"),
		filepath.Join(xdg, "herdr-core", "templates", "worker-codex.md"),
		filepath.Join(xdg, "herdr-core", "templates", "worker-pi.md"),
		filepath.Join(herdrHome, "mods", "first-mates", "main.js"),
		filepath.Join(herdrHome, "mods", "first-mates", "mod.json"),
		filepath.Join(herdrHome, "layouts", "first-mate.json"),
	}
	for _, dest := range expectedDests {
		info, err := os.Stat(dest)
		if err != nil {
			t.Errorf("expected installed file %s: %v", dest, err)
		} else if info.Size() == 0 {
			t.Errorf("expected non-empty file %s", dest)
		}
	}
	for _, f := range report.Files {
		if f.Status != "installed" {
			t.Errorf("expected installed for %s, got %s", f.Asset, f.Status)
		}
	}

	// 3. Re-running reports unchanged.
	second, err := Install(InstallOptions{
		XDGConfigHome: xdg,
		HerdrAppHome:  herdrHome,
	})
	if err != nil {
		t.Fatalf("second install failed: %v", err)
	}
	for _, f := range second.Files {
		if f.Status != "unchanged" {
			t.Errorf("expected unchanged for %s, got %s", f.Asset, f.Status)
		}
	}

	// 4. Modified file is skipped without --force, overwritten with --force.
	target := filepath.Join(xdg, "herdr-core", "templates", "first-mate.md")
	if err := os.WriteFile(target, []byte("custom edit"), 0o644); err != nil {
		t.Fatalf("modify target: %v", err)
	}

	third, err := Install(InstallOptions{
		XDGConfigHome: xdg,
		HerdrAppHome:  herdrHome,
	})
	if err != nil {
		t.Fatalf("third install failed: %v", err)
	}
	foundSkipped := false
	for _, f := range third.Files {
		if f.Dest == target {
			foundSkipped = true
			if f.Status != "skipped" {
				t.Errorf("expected skipped for modified file, got %s", f.Status)
			}
		}
	}
	if !foundSkipped {
		t.Fatalf("target %s not found in report", target)
	}
	got, _ := os.ReadFile(target)
	if string(got) != "custom edit" {
		t.Errorf("modified file should not have been overwritten without --force")
	}

	fourth, err := Install(InstallOptions{
		Force:         true,
		XDGConfigHome: xdg,
		HerdrAppHome:  herdrHome,
	})
	if err != nil {
		t.Fatalf("force install failed: %v", err)
	}
	for _, f := range fourth.Files {
		if f.Dest == target && f.Status != "updated" {
			t.Errorf("expected updated with --force, got %s", f.Status)
		}
	}
	gotAfterForce, _ := os.ReadFile(target)
	if string(gotAfterForce) == "custom edit" {
		t.Errorf("expected --force to overwrite modified file")
	}
}
