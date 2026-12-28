package main

import "testing"

func TestCheckContentDetectsCompoundLabelsAndHeadings(t *testing.T) {
	yamlSample := `
name: "Lint, Test & Build"
body:
  - type: textarea
    attributes:
      label: Reproduction and Environment
      value: |
        - OS and Go version:
        - OS:
`
	got := checkContent(".github/ISSUE_TEMPLATE/bug_report.yml", yamlSample)
	if len(got) != 3 {
		t.Fatalf("expected 3 YAML violations, got %d: %+v", len(got), got)
	}

	mdSample := "# API Design and Error Handling\n\n- **Issue tracking & tickets** -> docs/standards/issue-tracker.md\n- Normal sentence mentioning `make fmt-check && make lint` and tests.\n"
	gotMD := checkContent("docs/standards/api.md", mdSample)
	if len(gotMD) != 2 {
		t.Fatalf("expected 2 Markdown violations, got %d: %+v", len(gotMD), gotMD)
	}
}

func TestCheckContentAcceptsSplitSingleConceptLabels(t *testing.T) {
	yamlSample := `
name: "Verify"
body:
  - type: textarea
    attributes:
      label: Reproduction
      value: |
        - OS:
        - Go version:
`
	if got := checkContent(".github/ISSUE_TEMPLATE/bug_report.yml", yamlSample); len(got) != 0 {
		t.Fatalf("expected 0 YAML violations, got %+v", got)
	}

	mdSample := "# API Contracts\n\n- **Issue Tracking** -> docs/standards/issue-tracker.md\n"
	if got := checkContent("AGENTS.md", mdSample); len(got) != 0 {
		t.Fatalf("expected 0 Markdown violations, got %+v", got)
	}
}
