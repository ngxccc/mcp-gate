package adapters

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"mcp-gate/internal/config"
)

//go:embed all:templates
var templateFS embed.FS

// Target names for supported host adapters.
const (
	TargetAgy = "agy"
	TargetOMP = "omp"
)

// Options controls template rendering and installation.
type Options struct {
	Profile string // "fast" (default) or "full"
	Binary  string // binary name or absolute path (default: "mcp-gate")
	Version string // default: config.Version
	Force   bool   // overwrite existing files on Install
}

// RenderedFile represents one rendered adapter file.
type RenderedFile struct {
	RelPath string
	Content string
}

// InstallResult summarizes files written or skipped by Install.
type InstallResult struct {
	Target  string
	DestDir string
	Written []string
	Skipped []string
}

// SupportedTargets returns the list of valid host adapter names.
func SupportedTargets() []string {
	return []string{TargetAgy, TargetOMP}
}

// ValidateTarget normalizes and validates a target name.
func ValidateTarget(target string) (string, error) {
	t := strings.ToLower(strings.TrimSpace(target))
	switch t {
	case TargetAgy, TargetOMP:
		return t, nil
	default:
		return "", fmt.Errorf("unknown adapter target %q (expected agy or omp)", target)
	}
}

// DefaultDestDir returns the default installation directory for a target.
func DefaultDestDir(target string, global bool, projectDir, userHome string) (string, error) {
	t, err := ValidateTarget(target)
	if err != nil {
		return "", err
	}
	if global {
		if strings.TrimSpace(userHome) == "" {
			userHome, err = os.UserHomeDir()
			if err != nil {
				return "", fmt.Errorf("resolve home dir: %w", err)
			}
		}
		switch t {
		case TargetAgy:
			if gemHome := strings.TrimSpace(os.Getenv("GEMINI_HOME")); gemHome != "" {
				return filepath.Join(gemHome, "config", "plugins", "mcp-gate"), nil
			}
			return filepath.Join(userHome, ".gemini", "config", "plugins", "mcp-gate"), nil
		case TargetOMP:
			return filepath.Join(userHome, ".config", "omp", "mcp-gate"), nil
		}
	}
	base := strings.TrimSpace(projectDir)
	if base == "" {
		base, err = os.Getwd()
		if err != nil {
			return "", fmt.Errorf("getwd: %w", err)
		}
	}
	absBase, err := filepath.Abs(base)
	if err != nil {
		return "", fmt.Errorf("abs path: %w", err)
	}
	switch t {
	case TargetAgy:
		return filepath.Join(absBase, ".agents", "plugins", "mcp-gate"), nil
	case TargetOMP:
		return filepath.Join(absBase, ".omp", "mcp-gate"), nil
	}
	return "", fmt.Errorf("unsupported target %q", t)
}

// Render renders all embedded template files for target without touching disk.
func Render(target string, opts Options) ([]RenderedFile, error) {
	t, err := ValidateTarget(target)
	if err != nil {
		return nil, err
	}
	profile := strings.ToLower(strings.TrimSpace(opts.Profile))
	if profile == "" {
		profile = "fast"
	}
	if profile != "fast" && profile != "full" {
		return nil, fmt.Errorf("unknown profile %q (expected fast or full)", opts.Profile)
	}
	binary := strings.TrimSpace(opts.Binary)
	if binary == "" {
		binary = "mcp-gate"
	}
	version := strings.TrimSpace(opts.Version)
	if version == "" {
		version = config.Version
	}

	// JSON-safe escaped string content (without surrounding quotes).
	binJSONBytes, _ := json.Marshal(binary)
	binJSON := strings.TrimSuffix(strings.TrimPrefix(string(binJSONBytes), `"`), `"`)

	repl := strings.NewReplacer(
		"{{BINARY_JSON}}", binJSON,
		"{{BINARY}}", binary,
		"{{PROFILE}}", profile,
		"{{VERSION}}", version,
	)

	root := "templates/" + t
	var files []RenderedFile
	err = fs.WalkDir(templateFS, root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		raw, err := templateFS.ReadFile(p)
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(p, root+"/")
		files = append(files, RenderedFile{
			RelPath: rel,
			Content: repl.Replace(string(raw)),
		})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("render templates for %s: %w", t, err)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].RelPath < files[j].RelPath })
	return files, nil
}

// Install writes rendered adapter files into destDir. Existing files are
// skipped unless opts.Force is true.
func Install(target, destDir string, opts Options) (InstallResult, error) {
	t, err := ValidateTarget(target)
	if err != nil {
		return InstallResult{}, err
	}
	absDest, err := filepath.Abs(destDir)
	if err != nil {
		return InstallResult{}, fmt.Errorf("abs dest: %w", err)
	}
	files, err := Render(t, opts)
	if err != nil {
		return InstallResult{}, err
	}
	res := InstallResult{
		Target:  t,
		DestDir: absDest,
	}
	for _, f := range files {
		dst := filepath.Join(absDest, filepath.FromSlash(f.RelPath))
		if !opts.Force {
			if _, statErr := os.Stat(dst); statErr == nil {
				res.Skipped = append(res.Skipped, f.RelPath)
				continue
			}
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return res, fmt.Errorf("mkdir %s: %w", filepath.Dir(dst), err)
		}
		if err := os.WriteFile(dst, []byte(f.Content), 0o644); err != nil {
			return res, fmt.Errorf("write %s: %w", dst, err)
		}
		res.Written = append(res.Written, f.RelPath)
	}
	return res, nil
}
