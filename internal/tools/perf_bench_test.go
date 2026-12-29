package tools

import (
	"fmt"
	"mcp-gate/internal/config"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// BenchmarkDiscoverSkills measures steady-state TTL cache hit vs full disk walk
// across 57 skill directories (matching production scale).
func BenchmarkDiscoverSkills(b *testing.B) {
	home := b.TempDir()
	skillsDir := b.TempDir()
	for i := 0; i < 57; i++ {
		name := fmt.Sprintf("skill-%02d", i)
		dir := filepath.Join(skillsDir, name)
		if err := os.MkdirAll(filepath.Join(dir, "references"), 0o755); err != nil {
			b.Fatal(err)
		}
		md := fmt.Sprintf("---\nname: %s\ndescription: Benchmark skill %d for testing discovery latency\ncategory: engineering\n---\n# %s\nBody content.\n", name, i, name)
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(md), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	cfg, err := config.NewState(home)
	if err != nil {
		b.Fatal(err)
	}
	if _, err := cfg.AddSkillsDir(skillsDir); err != nil {
		b.Fatal(err)
	}
	reg := NewRegistry(cfg)
	// Warm once so Cached starts hot.
	_ = reg.DiscoverSkills()

	b.Run("Uncached_BeforePR42", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			reg.skillsMu.Lock()
			reg.skillsCacheAt = time.Time{}
			reg.skillsMu.Unlock()
			out := reg.DiscoverSkills()
			if len(out) != 57 {
				b.Fatalf("expected 57 skills, got %d", len(out))
			}
		}
	})

	b.Run("Cached_AfterPR42", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			out := reg.DiscoverSkills()
			if len(out) != 57 {
				b.Fatalf("expected 57 skills, got %d", len(out))
			}
		}
	})
}

func makeBenchLines(total int) (string, []string, []int, string) {
	lines := make([]string, total)
	for i := 0; i < total; i++ {
		lines[i] = fmt.Sprintf("\t\tvalue%03d := computeSomething(ctx, argA, argB, %d) // comment %d", i, i*3, i)
	}
	content := strings.Join(lines, "\n") + "\n"
	offsets := make([]int, len(lines))
	pos := 0
	for i, l := range lines {
		offsets[i] = pos
		pos += len(l) + 1
	}
	// Target block near the end (lines 450..474) with shifted indentation
	// so Tier 3/4/5 must scan most of the file before matching.
	var tLines []string
	for i := 450; i < 475; i++ {
		tLines = append(tLines, strings.TrimPrefix(lines[i], "\t"))
	}
	return content, lines, offsets, strings.Join(tLines, "\n")
}

// Old O(W*K) Tier 3 implementation (pre-PR #42) for apples-to-apples comparison.
func findNormalizedLineBlockOld(content string, fileLines []string, offsets []int, startLine, endLine int, target, repl string) []resolvedSpan {
	trimTarget := strings.TrimSuffix(target, "\n")
	tLines := strings.Split(trimTarget, "\n")
	targetIndent := commonIndent(tLines)
	normTarget := make([]string, len(tLines))
	for i, l := range tLines {
		normTarget[i] = normalizeConfusables(strings.TrimPrefix(l, targetIndent))
	}
	var hits []resolvedSpan
	maxStart := endLine - len(tLines) + 1
	for sLine := startLine; sLine <= maxStart; sLine++ {
		cand := fileLines[sLine-1 : sLine-1+len(tLines)]
		fileIndent := commonIndent(cand)
		matched := true
		for k := 0; k < len(tLines); k++ {
			if normalizeConfusables(strings.TrimPrefix(cand[k], fileIndent)) != normTarget[k] {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}
		bEnd := len(content)
		if idx := sLine - 1 + len(tLines); idx < len(offsets) {
			bEnd = offsets[idx] - 1
		}
		hits = append(hits, resolvedSpan{start: offsets[sLine-1], end: bEnd, replacement: repl})
	}
	return hits
}

// Old O(W*K) Tier 4 implementation (pre-PR #42) for apples-to-apples comparison.
func findTrimmedLineBlockOld(content string, fileLines []string, offsets []int, startLine, endLine int, target, repl string) []resolvedSpan {
	trimTarget := strings.TrimSuffix(target, "\n")
	tLines := strings.Split(trimTarget, "\n")
	normTarget := make([]string, len(tLines))
	for i, l := range tLines {
		normTarget[i] = strings.TrimSpace(normalizeConfusables(l))
	}
	var hits []resolvedSpan
	maxStart := endLine - len(tLines) + 1
	for sLine := startLine; sLine <= maxStart; sLine++ {
		cand := fileLines[sLine-1 : sLine-1+len(tLines)]
		matched := true
		for k := 0; k < len(tLines); k++ {
			if strings.TrimSpace(normalizeConfusables(cand[k])) != normTarget[k] {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}
		bEnd := len(content)
		if idx := sLine - 1 + len(tLines); idx < len(offsets) {
			bEnd = offsets[idx] - 1
		}
		hits = append(hits, resolvedSpan{start: offsets[sLine-1], end: bEnd, replacement: repl})
	}
	return hits
}

// Old O(W*K) Tier 5 implementation (pre-PR #42) for apples-to-apples comparison.
func findCollapsedWhitespaceLineBlockOld(content string, fileLines []string, offsets []int, startLine, endLine int, target, repl string) []resolvedSpan {
	trimTarget := strings.TrimSuffix(target, "\n")
	tLines := strings.Split(trimTarget, "\n")
	normTarget := make([]string, len(tLines))
	for i, l := range tLines {
		normTarget[i] = collapseHorizontalWS(l)
	}
	var hits []resolvedSpan
	maxStart := endLine - len(tLines) + 1
	for sLine := startLine; sLine <= maxStart; sLine++ {
		cand := fileLines[sLine-1 : sLine-1+len(tLines)]
		matched := true
		for k := 0; k < len(tLines); k++ {
			if collapseHorizontalWS(cand[k]) != normTarget[k] {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}
		bEnd := len(content)
		if idx := sLine - 1 + len(tLines); idx < len(offsets) {
			bEnd = offsets[idx] - 1
		}
		hits = append(hits, resolvedSpan{start: offsets[sLine-1], end: bEnd, replacement: repl})
	}
	return hits
}

func BenchmarkFindLineBlock(b *testing.B) {
	content, fileLines, offsets, target := makeBenchLines(500)
	repl := target

	b.Run("Tier3_Old_BeforePR42", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			hits := findNormalizedLineBlockOld(content, fileLines, offsets, 1, len(fileLines), target, repl)
			if len(hits) != 1 {
				b.Fatalf("expected 1 hit, got %d", len(hits))
			}
		}
	})
	b.Run("Tier3_New_AfterPR42", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			hits := findNormalizedLineBlock(content, fileLines, offsets, 1, len(fileLines), target, repl)
			if len(hits) != 1 {
				b.Fatalf("expected 1 hit, got %d", len(hits))
			}
		}
	})

	b.Run("Tier4_Old_BeforePR42", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			hits := findTrimmedLineBlockOld(content, fileLines, offsets, 1, len(fileLines), target, repl)
			if len(hits) != 1 {
				b.Fatalf("expected 1 hit, got %d", len(hits))
			}
		}
	})
	b.Run("Tier4_New_AfterPR42", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			hits := findTrimmedLineBlock(content, fileLines, offsets, 1, len(fileLines), target, repl)
			if len(hits) != 1 {
				b.Fatalf("expected 1 hit, got %d", len(hits))
			}
		}
	})

	b.Run("Tier5_Old_BeforePR42", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			hits := findCollapsedWhitespaceLineBlockOld(content, fileLines, offsets, 1, len(fileLines), target, repl)
			if len(hits) != 1 {
				b.Fatalf("expected 1 hit, got %d", len(hits))
			}
		}
	})
	b.Run("Tier5_New_AfterPR42", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			hits := findCollapsedWhitespaceLineBlock(content, fileLines, offsets, 1, len(fileLines), target, repl)
			if len(hits) != 1 {
				b.Fatalf("expected 1 hit, got %d", len(hits))
			}
		}
	})
}

func makeRepeatedPrefixLines(total int) (string, []string, []int, string) {
	lines := make([]string, total)
	for i := 0; i < total; i++ {
		if i%25 == 24 {
			lines[i] = fmt.Sprintf("\t\treturn fmt.Errorf(\"branch %d: %%w\", err)", i/25)
		} else {
			lines[i] = "\t\tif err := validate(ctx, req); err != nil { // repeated prefix line"
		}
	}
	content := strings.Join(lines, "\n") + "\n"
	offsets := make([]int, len(lines))
	pos := 0
	for i, l := range lines {
		offsets[i] = pos
		pos += len(l) + 1
	}
	// Target block matches the final 25-line block (lines 475..499),
	// so every earlier window shares 24 identical lines before mismatching.
	var tLines []string
	for i := 475; i < 500; i++ {
		tLines = append(tLines, strings.TrimPrefix(lines[i], "\t"))
	}
	return content, lines, offsets, strings.Join(tLines, "\n")
}

func BenchmarkFindLineBlockRepeatedPrefix(b *testing.B) {
	content, fileLines, offsets, target := makeRepeatedPrefixLines(500)
	repl := target

	b.Run("Tier3_Old_NoSlice", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			hits := findNormalizedLineBlockOld(content, fileLines, offsets, 1, len(fileLines), target, repl)
			if len(hits) != 1 {
				b.Fatalf("expected 1 hit, got %d", len(hits))
			}
		}
	})
	b.Run("Tier3_Lazy", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			hits := findNormalizedLineBlock(content, fileLines, offsets, 1, len(fileLines), target, repl)
			if len(hits) != 1 {
				b.Fatalf("expected 1 hit, got %d", len(hits))
			}
		}
	})

	b.Run("Tier4_Old_NoSlice", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			hits := findTrimmedLineBlockOld(content, fileLines, offsets, 1, len(fileLines), target, repl)
			if len(hits) != 1 {
				b.Fatalf("expected 1 hit, got %d", len(hits))
			}
		}
	})
	b.Run("Tier4_Lazy", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			hits := findTrimmedLineBlock(content, fileLines, offsets, 1, len(fileLines), target, repl)
			if len(hits) != 1 {
				b.Fatalf("expected 1 hit, got %d", len(hits))
			}
		}
	})

	b.Run("Tier5_Old_NoSlice", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			hits := findCollapsedWhitespaceLineBlockOld(content, fileLines, offsets, 1, len(fileLines), target, repl)
			if len(hits) != 1 {
				b.Fatalf("expected 1 hit, got %d", len(hits))
			}
		}
	})
	b.Run("Tier5_Lazy", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			hits := findCollapsedWhitespaceLineBlock(content, fileLines, offsets, 1, len(fileLines), target, repl)
			if len(hits) != 1 {
				b.Fatalf("expected 1 hit, got %d", len(hits))
			}
		}
	})
}

func makeDiffPair(n int) (string, string) {
	oldL := make([]string, n)
	newL := make([]string, n)
	for i := 0; i < n; i++ {
		oldL[i] = fmt.Sprintf("line %04d original content", i)
		if i%5 == 0 {
			newL[i] = fmt.Sprintf("line %04d modified content", i)
		} else {
			newL[i] = oldL[i]
		}
	}
	return strings.Join(oldL, "\n"), strings.Join(newL, "\n")
}

// Old [][]int LCS DP allocation (pre-PR #42) for direct comparison.
func lcsTable2DOld(midOld, midNew []string) int {
	m, n := len(midOld), len(midNew)
	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			if midOld[i] == midNew[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	return dp[0][0]
}

// New flat []int32 LCS DP allocation (PR #42).
func lcsTableFlatNew(midOld, midNew []string) int {
	m, n := len(midOld), len(midNew)
	cols := n + 1
	dp := make([]int32, (m+1)*cols)
	for i := m - 1; i >= 0; i-- {
		row := i * cols
		nextRow := row + cols
		for j := n - 1; j >= 0; j-- {
			if midOld[i] == midNew[j] {
				dp[row+j] = dp[nextRow+j+1] + 1
			} else if dp[nextRow+j] >= dp[row+j+1] {
				dp[row+j] = dp[nextRow+j]
			} else {
				dp[row+j] = dp[row+j+1]
			}
		}
	}
	return int(dp[0])
}

func BenchmarkLCSDP(b *testing.B) {
	for _, size := range []int{20, 100, 400} {
		before, after := makeDiffPair(size)
		oldL := strings.Split(before, "\n")
		newL := strings.Split(after, "\n")

		b.Run(fmt.Sprintf("2D_int_BeforePR42/n=%d", size), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = lcsTable2DOld(oldL, newL)
			}
		})
		b.Run(fmt.Sprintf("Flat_int32_AfterPR42/n=%d", size), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = lcsTableFlatNew(oldL, newL)
			}
		})
	}
}
