package assets

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

//go:embed all:files
var Files embed.FS

// InstallOptions controls where and how embedded First Mate assets are installed.
type InstallOptions struct {
	DryRun        bool
	Force         bool
	HomeDir       string
	XDGConfigHome string
	HerdrAppHome  string
}

// FileResult describes the outcome for a single asset file during setup.
type FileResult struct {
	Asset  string `json:"asset"`
	Dest   string `json:"dest"`
	Status string `json:"status"`
	Note   string `json:"note,omitempty"`
}

// InstallTargets holds the resolved destination directories.
type InstallTargets struct {
	TemplatesDir string `json:"templates_dir"`
	ModsDir      string `json:"mods_dir"`
	LayoutsDir   string `json:"layouts_dir"`
}

// InstallReport summarizes a setup run.
type InstallReport struct {
	DryRun  bool           `json:"dry_run"`
	Force   bool           `json:"force"`
	Targets InstallTargets `json:"targets"`
	Files   []FileResult   `json:"files"`
}

// TemplateBody reads an embedded herdr-core template (without .md) and returns
// its markdown body with leading YAML frontmatter stripped.
func TemplateBody(name string) (string, error) {
	assetPath := path.Join("files", "herdr-core", "templates", name+".md")
	raw, err := Files.ReadFile(assetPath)
	if err != nil {
		return "", fmt.Errorf("read embedded template %q: %w", name, err)
	}
	return stripFrontmatter(string(raw)), nil
}

func stripFrontmatter(content string) string {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(normalized, "---\n") {
		return strings.TrimSpace(normalized)
	}
	rest := normalized[len("---\n"):]
	idx := strings.Index(rest, "\n---\n")
	if idx == -1 {
		if strings.HasSuffix(rest, "\n---") {
			return ""
		}
		return strings.TrimSpace(normalized)
	}
	return strings.TrimSpace(rest[idx+len("\n---\n"):])
}

// ResolveTargets computes destination directories honoring options and env vars.
func ResolveTargets(opts InstallOptions) (InstallTargets, error) {
	home := opts.HomeDir
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return InstallTargets{}, fmt.Errorf("resolve home directory: %w", err)
		}
	}

	xdg := opts.XDGConfigHome
	if xdg == "" {
		xdg = os.Getenv("XDG_CONFIG_HOME")
	}
	if xdg == "" {
		xdg = filepath.Join(home, ".config")
	}

	herdrHome := opts.HerdrAppHome
	if herdrHome == "" {
		herdrHome = os.Getenv("HERDR_APP_HOME")
	}
	if herdrHome == "" {
		herdrHome = filepath.Join(xdg, "herdr-app")
	}

	return InstallTargets{
		TemplatesDir: filepath.Join(xdg, "herdr-core", "templates"),
		ModsDir:      filepath.Join(herdrHome, "mods", "first-mates"),
		LayoutsDir:   filepath.Join(herdrHome, "layouts"),
	}, nil
}

type assetMapping struct {
	assetPath string
	destPath  string
}

// Install copies embedded templates, Herdr sidebar mod, and Herdr layout to disk.
func Install(opts InstallOptions) (*InstallReport, error) {
	targets, err := ResolveTargets(opts)
	if err != nil {
		return nil, err
	}

	var mappings []assetMapping

	// 1. herdr-core/templates/*.md
	templatesRoot := "files/herdr-core/templates"
	entries, err := fs.ReadDir(Files, templatesRoot)
	if err != nil {
		return nil, fmt.Errorf("read embedded templates: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		mappings = append(mappings, assetMapping{
			assetPath: path.Join(templatesRoot, entry.Name()),
			destPath:  filepath.Join(targets.TemplatesDir, entry.Name()),
		})
	}

	// 2. herdr-app/mods/first-mates/*
	modsRoot := "files/herdr-app/mods/first-mates"
	err = fs.WalkDir(Files, modsRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel := strings.TrimPrefix(p, modsRoot+"/")
		mappings = append(mappings, assetMapping{
			assetPath: p,
			destPath:  filepath.Join(targets.ModsDir, filepath.FromSlash(rel)),
		})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk embedded mod assets: %w", err)
	}

	// 3. herdr-app/layouts/first-mate.json
	layoutAsset := "files/herdr-app/layouts/first-mate.json"
	if _, err := fs.Stat(Files, layoutAsset); err != nil {
		return nil, fmt.Errorf("stat embedded layout asset: %w", err)
	}
	mappings = append(mappings, assetMapping{
		assetPath: layoutAsset,
		destPath:  filepath.Join(targets.LayoutsDir, "first-mate.json"),
	})

	sort.Slice(mappings, func(i, j int) bool {
		return mappings[i].assetPath < mappings[j].assetPath
	})

	report := &InstallReport{
		DryRun:  opts.DryRun,
		Force:   opts.Force,
		Targets: targets,
		Files:   make([]FileResult, 0, len(mappings)),
	}

	for _, m := range mappings {
		data, err := Files.ReadFile(m.assetPath)
		if err != nil {
			return nil, fmt.Errorf("read embedded asset %s: %w", m.assetPath, err)
		}

		displayAsset := strings.TrimPrefix(m.assetPath, "files/")
		res := FileResult{
			Asset: displayAsset,
			Dest:  m.destPath,
		}

		existing, readErr := os.ReadFile(m.destPath)
		switch {
		case readErr != nil && os.IsNotExist(readErr):
			if opts.DryRun {
				res.Status = "would_install"
			} else {
				if err := os.MkdirAll(filepath.Dir(m.destPath), 0o755); err != nil {
					return nil, fmt.Errorf("mkdir %s: %w", filepath.Dir(m.destPath), err)
				}
				if err := os.WriteFile(m.destPath, data, 0o644); err != nil {
					return nil, fmt.Errorf("write %s: %w", m.destPath, err)
				}
				res.Status = "installed"
			}
		case readErr != nil:
			return nil, fmt.Errorf("read existing %s: %w", m.destPath, readErr)
		case bytes.Equal(existing, data):
			res.Status = "unchanged"
		case opts.Force:
			if opts.DryRun {
				res.Status = "would_update"
			} else {
				if err := os.WriteFile(m.destPath, data, 0o644); err != nil {
					return nil, fmt.Errorf("overwrite %s: %w", m.destPath, err)
				}
				res.Status = "updated"
			}
		default:
			res.Status = "skipped"
			res.Note = "already exists (use --force to overwrite)"
		}

		report.Files = append(report.Files, res)
	}

	return report, nil
}
