package adapters

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRenderAgyTemplatesValidJSON(t *testing.T) {
	files, err := Render(TargetAgy, Options{
		Profile: "fast",
		Binary:  `/usr/local/bin/mcp-gate`,
		Version: "0.2.0",
	})
	if err != nil {
		t.Fatalf("Render(agy): %v", err)
	}
	if len(files) != 5 {
		t.Fatalf("expected 5 agy template files, got %d", len(files))
	}

	byPath := map[string]string{}
	for _, f := range files {
		byPath[f.RelPath] = f.Content
		if strings.HasSuffix(f.RelPath, ".json") {
			if !json.Valid([]byte(f.Content)) {
				t.Errorf("%s is not valid JSON:\n%s", f.RelPath, f.Content)
			}
		}
	}

	for _, req := range []string{"assets/logo.svg", "plugin.json", "mcp_config.json", "hooks.json", "rules/AGENTS.md"} {
		if _, ok := byPath[req]; !ok {
			t.Errorf("missing required agy file %q", req)
		}
	}
	if !strings.Contains(byPath["mcp_config.json"], `"eager": true`) {
		t.Errorf("expected eager tools in mcp_config.json:\n%s", byPath["mcp_config.json"])
	}
	if !strings.Contains(byPath["hooks.json"], `snapshot --format agy-hook`) {
		t.Errorf("expected snapshot hook in hooks.json:\n%s", byPath["hooks.json"])
	}
	if !strings.Contains(byPath["rules/AGENTS.md"], `mcp-gate cli`) {
		t.Errorf("expected direct cli instructions in rules/AGENTS.md:\n%s", byPath["rules/AGENTS.md"])
	}
}

func TestRenderOMPTemplatesAndInstallIdempotency(t *testing.T) {
	dest := t.TempDir()
	res, err := Install(TargetOMP, dest, Options{Profile: "full"})
	if err != nil {
		t.Fatalf("Install(omp): %v", err)
	}
	if len(res.Written) != 2 || len(res.Skipped) != 0 {
		t.Fatalf("expected 2 written / 0 skipped, got %+v", res)
	}
	raw, err := os.ReadFile(filepath.Join(dest, "mcp.json"))
	if err != nil {
		t.Fatalf("read mcp.json: %v", err)
	}
	if !json.Valid(raw) || !strings.Contains(string(raw), `"full"`) {
		t.Fatalf("unexpected omp mcp.json:\n%s", string(raw))
	}

	// Second install without Force skips existing files.
	res2, err := Install(TargetOMP, dest, Options{Profile: "fast"})
	if err != nil {
		t.Fatalf("Install(omp) second run: %v", err)
	}
	if len(res2.Written) != 0 || len(res2.Skipped) != 2 {
		t.Fatalf("expected 0 written / 2 skipped, got %+v", res2)
	}

	// Install with Force overwrites.
	res3, err := Install(TargetOMP, dest, Options{Profile: "fast", Force: true})
	if err != nil {
		t.Fatalf("Install(omp) force: %v", err)
	}
	if len(res3.Written) != 2 || len(res3.Skipped) != 0 {
		t.Fatalf("expected 2 written / 0 skipped with Force, got %+v", res3)
	}
}
