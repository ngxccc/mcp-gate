package tools

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

const (
	maxDriftLines = 50
	utf8BOM       = "\xef\xbb\xbf"
)

type fileFormatMeta struct {
	hasBOM  bool
	useCRLF bool
	perm    os.FileMode
}

func detectFileFormat(raw string, perm os.FileMode) (string, fileFormatMeta) {
	if perm == 0 {
		perm = 0o644
	}
	meta := fileFormatMeta{perm: perm}
	body := raw
	if strings.HasPrefix(body, utf8BOM) {
		meta.hasBOM = true
		body = body[len(utf8BOM):]
	}
	crlf := strings.Count(body, "\r\n")
	lfOnly := strings.Count(body, "\n") - crlf
	if crlf > 0 && crlf >= lfOnly {
		meta.useCRLF = true
	}
	if crlf > 0 {
		body = strings.ReplaceAll(body, "\r\n", "\n")
	}
	return body, meta
}

func restoreFileFormat(body string, meta fileFormatMeta) string {
	out := body
	if meta.useCRLF {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	if meta.hasBOM {
		out = utf8BOM + out
	}
	return out
}

// resolveWriteTarget preserves in-workspace symlinks by resolving the symlink
// target (still confined inside wsRoot unless skipJail is true) and reading
// the existing file's permission bits.
func resolveWriteTarget(abs string) (targetAbs string, perm os.FileMode, existed bool) {
	perm = 0o644
	linfo, err := os.Lstat(abs)
	if err != nil {
		return abs, perm, false
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		if resolved, rerr := filepath.EvalSymlinks(abs); rerr == nil {
			targetAbs = resolved
			if sinfo, serr := os.Stat(resolved); serr == nil {
				return targetAbs, sinfo.Mode().Perm(), true
			}
			return targetAbs, perm, true
		}
	}
	return abs, linfo.Mode().Perm(), true
}

type resolvedSpan struct {
	hunkIdx     int
	start       int // byte offset in normalized content
	end         int // exclusive byte offset
	replacement string
}

// applyHunks resolves all hunks against the original normalized content before
// mutating anything (eliminating multi-hunk line drift), validates non-overlap,
// applies bounded drift recovery (<=50 lines), safe Unicode/whitespace fallback,
// and returns closest-line diagnostics on mismatch.
func applyHunks(content string, hunks []editHunk) (string, error) {
	normContent, meta := detectFileFormat(content, 0o644)
	lines := strings.Split(normContent, "\n")
	lineOffsets := buildLineOffsets(normContent)

	var spans []resolvedSpan
	for i, h := range hunks {
		if h.Target == "" {
			return "", fmt.Errorf("hunk %d: target is empty", i+1)
		}
		target := strings.ReplaceAll(h.Target, "\r\n", "\n")
		repl := strings.ReplaceAll(h.Replacement, "\r\n", "\n")

		matched, err := resolveHunkSpans(normContent, lines, lineOffsets, h, target, repl, i+1)
		if err != nil {
			return "", err
		}
		spans = append(spans, matched...)
	}

	// Sort spans by start offset and verify zero overlap.
	slices.SortFunc(spans, func(a, b resolvedSpan) int {
		if a.start != b.start {
			return a.start - b.start
		}
		return a.end - b.end
	})
	for i := 1; i < len(spans); i++ {
		prev := spans[i-1]
		cur := spans[i]
		if prev.end > cur.start {
			pLine := byteOffsetToLine(lineOffsets, prev.start)
			cLine := byteOffsetToLine(lineOffsets, cur.start)
			return "", fmt.Errorf("hunk %d overlaps hunk %d (lines %d and %d)", prev.hunkIdx, cur.hunkIdx, pLine, cLine)
		}
	}

	// Apply in reverse byte-offset order so earlier offsets stay valid.
	out := normContent
	for i := len(spans) - 1; i >= 0; i-- {
		sp := spans[i]
		out = out[:sp.start] + sp.replacement + out[sp.end:]
	}
	return restoreFileFormat(out, meta), nil
}

func buildLineOffsets(s string) []int {
	offsets := []int{0}
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			offsets = append(offsets, i+1)
		}
	}
	return offsets
}

func byteOffsetToLine(offsets []int, pos int) int {
	idx, found := slices.BinarySearch(offsets, pos)
	if found {
		return idx + 1
	}
	if idx <= 0 {
		return 1
	}
	return idx
}

func lineRangeToByteBounds(s string, offsets []int, startLine, endLine int) (int, int, error) {
	total := len(offsets)
	sLine := startLine
	if sLine <= 0 {
		sLine = 1
	}
	eLine := endLine
	if eLine <= 0 || eLine > total {
		eLine = total
	}
	if sLine > total || eLine < sLine {
		return 0, 0, fmt.Errorf("invalid line range %d-%d (file has %d lines)", sLine, eLine, total)
	}
	byteStart := offsets[sLine-1]
	byteEnd := len(s)
	if eLine < total {
		// Exclude the newline separating eLine and eLine+1 so window matches lines[sLine-1:eLine].
		byteEnd = offsets[eLine] - 1
	}
	return byteStart, byteEnd, nil
}

func findAllExact(haystack, needle string, baseOffset int) [][2]int {
	var hits [][2]int
	pos := 0
	for {
		idx := strings.Index(haystack[pos:], needle)
		if idx < 0 {
			break
		}
		abs := baseOffset + pos + idx
		hits = append(hits, [2]int{abs, abs + len(needle)})
		pos += idx + len(needle)
	}
	return hits
}

func resolveHunkSpans(content string, lines []string, offsets []int, h editHunk, target, repl string, hunkNum int) ([]resolvedSpan, error) {
	hasWindow := h.StartLine > 0 || h.EndLine > 0
	winStart, winEnd := 0, len(content)
	if hasWindow {
		var err error
		winStart, winEnd, err = lineRangeToByteBounds(content, offsets, h.StartLine, h.EndLine)
		if err != nil {
			return nil, fmt.Errorf("hunk %d: %w", hunkNum, err)
		}
	}

	// Tier 1: Exact match in requested window (or full file).
	hits := findAllExact(content[winStart:winEnd], target, winStart)
	if len(hits) > 0 {
		if !h.ReplaceAll && len(hits) > 1 {
			return nil, fmt.Errorf("hunk %d: target matched %d times at lines %s (add startLine/endLine or replaceAll: true)%s",
				hunkNum, len(hits), formatHitLines(offsets, hits), formatHitContext(lines, offsets, hits))
		}
		out := make([]resolvedSpan, len(hits))
		for i, hit := range hits {
			out[i] = resolvedSpan{hunkIdx: hunkNum, start: hit[0], end: hit[1], replacement: repl}
		}
		return out, nil
	}

	// Tier 2: Drift-bounded exact recovery (<= maxDriftLines around window).
	if hasWindow && !h.ReplaceAll {
		sLine := h.StartLine
		if sLine <= 0 {
			sLine = 1
		}
		eLine := h.EndLine
		if eLine <= 0 || eLine > len(lines) {
			eLine = len(lines)
		}
		dStart := max(1, sLine-maxDriftLines)
		dEnd := min(len(lines), eLine+maxDriftLines)
		if bStart, bEnd, err := lineRangeToByteBounds(content, offsets, dStart, dEnd); err == nil {
			driftHits := findAllExact(content[bStart:bEnd], target, bStart)
			if len(driftHits) == 1 {
				return []resolvedSpan{{
					hunkIdx:     hunkNum,
					start:       driftHits[0][0],
					end:         driftHits[0][1],
					replacement: repl,
				}}, nil
			}
		}
	}

	// Tier 3: Normalized Unicode + whitespace/indentation-tolerant line-block match (unique only).
	if !h.ReplaceAll {
		searchStartLine, searchEndLine := 1, len(lines)
		if hasWindow {
			sLine := h.StartLine
			if sLine <= 0 {
				sLine = 1
			}
			eLine := h.EndLine
			if eLine <= 0 || eLine > len(lines) {
				eLine = len(lines)
			}
			searchStartLine = max(1, sLine-maxDriftLines)
			searchEndLine = min(len(lines), eLine+maxDriftLines)
		}
		normHits := findNormalizedLineBlock(content, lines, offsets, searchStartLine, searchEndLine, target, repl)
		if len(normHits) == 1 {
			normHits[0].hunkIdx = hunkNum
			return normHits, nil
		}
		if len(normHits) > 1 {
			hitPos := make([][2]int, len(normHits))
			for i, nh := range normHits {
				hitPos[i] = [2]int{nh.start, nh.end}
			}
			return nil, fmt.Errorf("hunk %d: normalized target matched %d times at lines %s (narrow startLine/endLine)%s",
				hunkNum, len(normHits), formatHitLines(offsets, hitPos), formatHitContext(lines, offsets, hitPos))
		}

		// Tier 4: Per-line trimmed-whitespace + confusable match (unique only).
		// Handles JSX/Rust/TS hunks where line 0 omits leading indent or nested
		// lines drift by a few spaces/tabs while every line's trimmed text matches.
		trimHits := findTrimmedLineBlock(content, lines, offsets, searchStartLine, searchEndLine, target, repl)
		if len(trimHits) == 1 {
			trimHits[0].hunkIdx = hunkNum
			return trimHits, nil
		}
		if len(trimHits) > 1 {
			hitPos := make([][2]int, len(trimHits))
			for i, th := range trimHits {
				hitPos[i] = [2]int{th.start, th.end}
			}
			return nil, fmt.Errorf("hunk %d: trimmed target matched %d times at lines %s (narrow startLine/endLine)%s",
				hunkNum, len(trimHits), formatHitLines(offsets, hitPos), formatHitContext(lines, offsets, hitPos))
		}

		// Tier 5: Collapsed internal horizontal whitespace + confusable match (unique only).
		// Handles Markdown table column padding and aligned struct/const assignments
		// where internal spacing differs while every token sequence matches.
		wsHits := findCollapsedWhitespaceLineBlock(content, lines, offsets, searchStartLine, searchEndLine, target, repl)
		if len(wsHits) == 1 {
			wsHits[0].hunkIdx = hunkNum
			return wsHits, nil
		}
		if len(wsHits) > 1 {
			hitPos := make([][2]int, len(wsHits))
			for i, wh := range wsHits {
				hitPos[i] = [2]int{wh.start, wh.end}
			}
			return nil, fmt.Errorf("hunk %d: whitespace-collapsed target matched %d times at lines %s (narrow startLine/endLine)%s",
				hunkNum, len(wsHits), formatHitLines(offsets, hitPos), formatHitContext(lines, offsets, hitPos))
		}
	}

	// Failure: build diagnostic message with closest-line snippet and hint.
	return nil, errors.New(formatMismatchDiagnostic(lines, h, target, hunkNum))
}

func formatHitLines(offsets []int, hits [][2]int) string {
	parts := make([]string, 0, min(len(hits), 5))
	for i := 0; i < len(hits) && i < 5; i++ {
		parts = append(parts, fmt.Sprintf("L%d", byteOffsetToLine(offsets, hits[i][0])))
	}
	if len(hits) > 5 {
		parts = append(parts, fmt.Sprintf("+%d more", len(hits)-5))
	}
	return strings.Join(parts, ", ")
}

func formatHitContext(lines []string, offsets []int, hits [][2]int) string {
	limit := min(len(hits), 4)
	if limit == 0 || len(lines) == 0 {
		return ""
	}
	var b strings.Builder
	for i := 0; i < limit; i++ {
		ln := byteOffsetToLine(offsets, hits[i][0])
		if ln < 1 || ln > len(lines) {
			continue
		}
		prev := ""
		for p := ln - 2; p >= max(0, ln-4); p-- {
			if t := strings.TrimSpace(lines[p]); t != "" {
				prev = truncateRunes(t, 60)
				break
			}
		}
		cur := truncateRunes(strings.TrimSpace(lines[ln-1]), 80)
		if prev != "" {
			fmt.Fprintf(&b, "\n  L%d (after %q): %s", ln, prev, cur)
		} else {
			fmt.Fprintf(&b, "\n  L%d: %s", ln, cur)
		}
	}
	return b.String()
}

// collapseHorizontalWS normalizes confusables, trims leading/trailing whitespace,
// and collapses internal runs of spaces/tabs to a single ASCII space.
func collapseHorizontalWS(s string) string {
	s = strings.TrimSpace(normalizeConfusables(s))
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	inWS := false
	for _, r := range s {
		if r == ' ' || r == '\t' {
			if !inWS {
				b.WriteByte(' ')
				inWS = true
			}
			continue
		}
		inWS = false
		b.WriteRune(r)
	}
	return b.String()
}

// normalizeConfusables maps common LLM Unicode substitutions (smart quotes,
// en/em dashes, NBSP) to ASCII and trims trailing horizontal whitespace.
func normalizeConfusables(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case '\u2018', '\u2019', '\u201A', '\u201B':
			b.WriteByte('\'')
		case '\u201C', '\u201D', '\u201E', '\u201F':
			b.WriteByte('"')
		case '\u2013', '\u2014', '\u2212':
			b.WriteByte('-')
		case '\u00A0', '\u2007', '\u202F':
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimRightFunc(b.String(), func(r rune) bool {
		return r == ' ' || r == '\t'
	})
}

func leadingIndent(s string) string {
	i := 0
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return s[:i]
}

func commonIndent(lines []string) string {
	common := ""
	set := false
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		ind := leadingIndent(l)
		if !set {
			common = ind
			set = true
			continue
		}
		n := 0
		for n < len(common) && n < len(ind) && common[n] == ind[n] {
			n++
		}
		common = common[:n]
	}
	return common
}

func reindentReplacement(repl, targetIndent, fileIndent string) string {
	if targetIndent == fileIndent {
		return repl
	}
	rLines := strings.Split(repl, "\n")
	for i, l := range rLines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		if strings.HasPrefix(l, targetIndent) {
			rLines[i] = fileIndent + l[len(targetIndent):]
		} else {
			rLines[i] = fileIndent + strings.TrimLeft(l, " \t")
		}
	}
	return strings.Join(rLines, "\n")
}

// findNormalizedLineBlock matches whole-line blocks under confusable/trailing-ws
// and common-indent normalization, preserving the file's actual indentation.
// lazyLineCache caches per-line normalizations only after a candidate window
// matches its first line, avoiding slice allocation on typical files where
// windows mismatch immediately while staying O(W+K) on repeated-prefix files.
type lazyLineCache struct {
	lines []string
	start int // 0-based start index in lines
	win   int
	fn    func(string) string
	vals  []string
	done  []bool
}

func (c *lazyLineCache) get(offset int) string {
	if c.vals != nil && c.done[offset] {
		return c.vals[offset]
	}
	v := c.fn(c.lines[c.start+offset])
	if c.vals != nil {
		c.vals[offset] = v
		c.done[offset] = true
	}
	return v
}

func (c *lazyLineCache) enable(offset int, val string) {
	if c.vals == nil && c.win > 0 {
		c.vals = make([]string, c.win)
		c.done = make([]bool, c.win)
	}
	if c.vals != nil {
		c.vals[offset] = val
		c.done[offset] = true
	}
}

func findNormalizedLineBlock(content string, fileLines []string, offsets []int, startLine, endLine int, target, repl string) []resolvedSpan {
	hadTrailingNL := strings.HasSuffix(target, "\n")
	trimTarget := target
	if hadTrailingNL {
		trimTarget = trimTarget[:len(trimTarget)-1]
	}
	tLines := strings.Split(trimTarget, "\n")
	if len(tLines) == 0 {
		return nil
	}

	targetIndent := commonIndent(tLines)
	normTarget := make([]string, len(tLines))
	for i, l := range tLines {
		stripped := strings.TrimPrefix(l, targetIndent)
		normTarget[i] = normalizeConfusables(stripped)
	}

	cache := lazyLineCache{
		lines: fileLines,
		start: startLine - 1,
		win:   endLine - startLine + 1,
		fn:    normalizeConfusables,
	}

	var hits []resolvedSpan
	maxStart := endLine - len(tLines) + 1
	for sLine := startLine; sLine <= maxStart; sLine++ {
		cand := fileLines[sLine-1 : sLine-1+len(tLines)]
		fileIndent := commonIndent(cand)
		baseIdx := sLine - startLine
		firstNorm := cache.get(baseIdx)
		if strings.TrimPrefix(firstNorm, fileIndent) != normTarget[0] {
			continue
		}
		if len(tLines) > 1 {
			cache.enable(baseIdx, firstNorm)
		}
		matched := true
		for k := 1; k < len(tLines); k++ {
			if strings.TrimPrefix(cache.get(baseIdx+k), fileIndent) != normTarget[k] {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}
		bStart := offsets[sLine-1]
		lastLineIdx := sLine - 1 + len(tLines) - 1
		bEnd := len(content)
		if lastLineIdx+1 < len(offsets) {
			if hadTrailingNL {
				bEnd = offsets[lastLineIdx+1]
			} else {
				bEnd = offsets[lastLineIdx+1] - 1
			}
		}
		var adjRepl string
		if hadTrailingNL {
			trimmedRepl := strings.TrimSuffix(repl, "\n")
			adjRepl = reindentReplacement(trimmedRepl, targetIndent, fileIndent)
			if strings.HasSuffix(repl, "\n") {
				adjRepl += "\n"
			}
		} else {
			adjRepl = reindentReplacement(repl, targetIndent, fileIndent)
		}
		hits = append(hits, resolvedSpan{
			start:       bStart,
			end:         bEnd,
			replacement: adjRepl,
		})
	}
	return hits
}

// findTrimmedLineBlock matches whole-line blocks when every line matches after
// confusable normalization and TrimSpace. It preserves file indentation cleanly,
// including the common LLM case where only line 0 omits leading whitespace.
func findTrimmedLineBlock(content string, fileLines []string, offsets []int, startLine, endLine int, target, repl string) []resolvedSpan {
	if strings.TrimSpace(target) == "" {
		return nil
	}
	hadTrailingNL := strings.HasSuffix(target, "\n")
	trimTarget := target
	if hadTrailingNL {
		trimTarget = trimTarget[:len(trimTarget)-1]
	}
	tLines := strings.Split(trimTarget, "\n")
	if len(tLines) == 0 {
		return nil
	}
	normTarget := make([]string, len(tLines))
	for i, l := range tLines {
		normTarget[i] = strings.TrimSpace(normalizeConfusables(l))
	}

	cache := lazyLineCache{
		lines: fileLines,
		start: startLine - 1,
		win:   endLine - startLine + 1,
		fn: func(s string) string {
			return strings.TrimSpace(normalizeConfusables(s))
		},
	}

	targetIndent := commonIndent(tLines)
	var hits []resolvedSpan
	maxStart := endLine - len(tLines) + 1
	for sLine := startLine; sLine <= maxStart; sLine++ {
		cand := fileLines[sLine-1 : sLine-1+len(tLines)]
		baseIdx := sLine - startLine
		firstNorm := cache.get(baseIdx)
		if firstNorm != normTarget[0] {
			continue
		}
		if len(tLines) > 1 {
			cache.enable(baseIdx, firstNorm)
		}
		matched := true
		for k := 1; k < len(tLines); k++ {
			if cache.get(baseIdx+k) != normTarget[k] {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}
		bStart := offsets[sLine-1]
		lastLineIdx := sLine - 1 + len(tLines) - 1
		bEnd := len(content)
		if lastLineIdx+1 < len(offsets) {
			if hadTrailingNL {
				bEnd = offsets[lastLineIdx+1]
			} else {
				bEnd = offsets[lastLineIdx+1] - 1
			}
		}
		adjRepl := reindentTier4Replacement(repl, hadTrailingNL, targetIndent, cand)
		hits = append(hits, resolvedSpan{
			start:       bStart,
			end:         bEnd,
			replacement: adjRepl,
		})
	}
	return hits
}

// findCollapsedWhitespaceLineBlock matches whole-line blocks when every line
// matches after confusable normalization and collapsing internal horizontal
// whitespace runs (spaces/tabs) into a single space.
func findCollapsedWhitespaceLineBlock(content string, fileLines []string, offsets []int, startLine, endLine int, target, repl string) []resolvedSpan {
	if strings.TrimSpace(target) == "" {
		return nil
	}
	hadTrailingNL := strings.HasSuffix(target, "\n")
	trimTarget := target
	if hadTrailingNL {
		trimTarget = trimTarget[:len(trimTarget)-1]
	}
	tLines := strings.Split(trimTarget, "\n")
	if len(tLines) == 0 {
		return nil
	}
	normTarget := make([]string, len(tLines))
	for i, l := range tLines {
		normTarget[i] = collapseHorizontalWS(l)
	}
	if len(tLines) == 1 && len(normTarget[0]) < 4 {
		return nil
	}

	cache := lazyLineCache{
		lines: fileLines,
		start: startLine - 1,
		win:   endLine - startLine + 1,
		fn:    collapseHorizontalWS,
	}

	targetIndent := commonIndent(tLines)
	var hits []resolvedSpan
	maxStart := endLine - len(tLines) + 1
	for sLine := startLine; sLine <= maxStart; sLine++ {
		cand := fileLines[sLine-1 : sLine-1+len(tLines)]
		baseIdx := sLine - startLine
		firstNorm := cache.get(baseIdx)
		if firstNorm != normTarget[0] {
			continue
		}
		if len(tLines) > 1 {
			cache.enable(baseIdx, firstNorm)
		}
		matched := true
		for k := 1; k < len(tLines); k++ {
			if cache.get(baseIdx+k) != normTarget[k] {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}
		bStart := offsets[sLine-1]
		lastLineIdx := sLine - 1 + len(tLines) - 1
		bEnd := len(content)
		if lastLineIdx+1 < len(offsets) {
			if hadTrailingNL {
				bEnd = offsets[lastLineIdx+1]
			} else {
				bEnd = offsets[lastLineIdx+1] - 1
			}
		}
		adjRepl := reindentTier4Replacement(repl, hadTrailingNL, targetIndent, cand)
		hits = append(hits, resolvedSpan{
			start:       bStart,
			end:         bEnd,
			replacement: adjRepl,
		})
	}
	return hits
}

func reindentTier4Replacement(repl string, hadTrailingNL bool, targetIndent string, cand []string) string {
	trimmedRepl := repl
	keepTrailingNL := false
	if hadTrailingNL && strings.HasSuffix(repl, "\n") {
		trimmedRepl = strings.TrimSuffix(repl, "\n")
		keepTrailingNL = true
	}
	fileIndent := commonIndent(cand)
	rLines := strings.Split(trimmedRepl, "\n")
	replIndent := commonIndent(rLines)

	var out string
	switch {
	case len(rLines) > 1 && replIndent == "" && leadingIndent(rLines[0]) == "" &&
		strings.TrimSpace(rLines[0]) != "" && leadingIndent(cand[0]) != "" &&
		strings.HasPrefix(commonIndent(rLines[1:]), fileIndent) && fileIndent != "":
		// Line 0 omitted leading indent while lines 1..N already carry full file indent.
		rLines[0] = leadingIndent(cand[0]) + rLines[0]
		out = strings.Join(rLines, "\n")
	default:
		baseIndent := targetIndent
		if baseIndent == "" && replIndent != "" {
			baseIndent = replIndent
		}
		out = reindentReplacement(trimmedRepl, baseIndent, fileIndent)
	}
	if keepTrailingNL {
		out += "\n"
	}
	return out
}

func formatMismatchDiagnostic(fileLines []string, h editHunk, target string, hunkNum int) string {
	tLines := strings.Split(strings.TrimSuffix(target, "\n"), "\n")
	anchor := ""
	anchorIdx := -1
	for i, tl := range tLines {
		if strings.TrimSpace(tl) != "" {
			anchor = strings.TrimSpace(tl)
			anchorIdx = i
			break
		}
	}
	if anchor == "" {
		return fmt.Sprintf("hunk %d: target not found", hunkNum)
	}

	bestLine := -1
	bestScore := 0.0
	anchorTokens := tokenizeForSim(anchor)

	lo, hi := 0, len(fileLines)-1
	if h.StartLine > 0 || h.EndLine > 0 {
		s := h.StartLine
		if s <= 0 {
			s = 1
		}
		e := h.EndLine
		if e <= 0 || e > len(fileLines) {
			e = len(fileLines)
		}
		lo = max(0, s-1-80)
		hi = min(len(fileLines)-1, e-1+80)
	}

	for i := lo; i <= hi; i++ {
		cand := strings.TrimSpace(fileLines[i])
		if cand == "" {
			continue
		}
		score := lineSimilarity(anchor, cand, anchorTokens)
		if score > bestScore {
			bestScore = score
			bestLine = i
		}
	}

	if bestLine < 0 || bestScore < 0.35 {
		return fmt.Sprintf("hunk %d: target not found", hunkNum)
	}

	from := max(0, bestLine-1)
	to := min(len(fileLines)-1, bestLine+min(len(tLines), 3))
	hint := ""
	if collapseHorizontalWS(fileLines[bestLine]) == collapseHorizontalWS(anchor) {
		diffOffset := -1
		for k := 1; anchorIdx+k < len(tLines) && bestLine+k < len(fileLines); k++ {
			if collapseHorizontalWS(fileLines[bestLine+k]) != collapseHorizontalWS(tLines[anchorIdx+k]) {
				diffOffset = k
				break
			}
		}
		if diffOffset > 0 {
			diffFileIdx := bestLine + diffOffset
			from = max(0, diffFileIdx-1)
			to = min(len(fileLines)-1, diffFileIdx+2)
			hint = fmt.Sprintf(" (hint: line %d matched L%d; first diff at target line %d vs file L%d)",
				anchorIdx+1, bestLine+1, anchorIdx+diffOffset+1, diffFileIdx+1)
		} else {
			hint = " (hint: line text matches when trimmed; check indentation/tabs or surrounding lines)"
		}
	}
	var snippet strings.Builder
	for i := from; i <= to; i++ {
		fmt.Fprintf(&snippet, "\n  %4d | %s", i+1, truncateRunes(fileLines[i], 140))
	}
	return fmt.Sprintf("hunk %d: target not found%s; closest near L%d:%s", hunkNum, hint, bestLine+1, snippet.String())
}

func tokenizeForSim(s string) map[string]bool {
	out := make(map[string]bool)
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			out[strings.ToLower(cur.String())] = true
			cur.Reset()
		}
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

func lineSimilarity(a, b string, aTokens map[string]bool) float64 {
	if a == b {
		return 1.0
	}
	if strings.Contains(b, a) || strings.Contains(a, b) {
		shortLen := min(len(a), len(b))
		longLen := max(len(a), len(b))
		if longLen > 0 {
			return 0.6 + 0.4*float64(shortLen)/float64(longLen)
		}
	}
	if len(aTokens) == 0 {
		return 0
	}
	bTokens := tokenizeForSim(b)
	if len(bTokens) == 0 {
		return 0
	}
	inter := 0
	for t := range aTokens {
		if bTokens[t] {
			inter++
		}
	}
	union := len(aTokens) + len(bTokens) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

// buildMultiHunkDiff computes a compact unified diff with separate @@ hunks
// when changes are far apart, using LCS for normal files and falling back to
// single-block prefix/suffix trim for very large files.
func buildMultiHunkDiff(rel, before, after string, existed bool, ctxLines int) string {
	if !existed {
		lines := strings.Split(after, "\n")
		limit := min(len(lines), 20)
		var b strings.Builder
		fmt.Fprintf(&b, "--- /dev/null\n+++ %s\n@@ -0,0 +1,%d @@\n", rel, len(lines))
		for i := 0; i < limit; i++ {
			b.WriteByte('+')
			b.WriteString(lines[i])
			b.WriteByte('\n')
		}
		if len(lines) > limit {
			fmt.Fprintf(&b, "... (+%d more lines)\n", len(lines)-limit)
		}
		return strings.TrimSuffix(b.String(), "\n")
	}
	if before == after {
		return "(no content change)"
	}

	oldLines := strings.Split(before, "\n")
	newLines := strings.Split(after, "\n")

	// Trim common prefix & suffix first to keep LCS DP table small.
	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	oldEnd := len(oldLines)
	newEnd := len(newLines)
	for oldEnd > prefix && newEnd > prefix && oldLines[oldEnd-1] == newLines[newEnd-1] {
		oldEnd--
		newEnd--
	}

	midOld := oldLines[prefix:oldEnd]
	midNew := newLines[prefix:newEnd]

	// Guard DP memory: if midOld*midNew > 250_000, emit single compact hunk.
	if len(midOld)*len(midNew) > 250_000 {
		return buildSingleBlockDiff(rel, oldLines, newLines, prefix, oldEnd, newEnd, ctxLines)
	}

	type diffOp struct {
		kind byte // ' ', '-', '+'
		line string
		oldL int // 1-based
		newL int // 1-based
	}

	// Build flat int32 LCS table on trimmed middle region (single allocation).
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

	var ops []diffOp
	// Include leading context before prefix.
	leadStart := max(0, prefix-ctxLines)
	for i := leadStart; i < prefix; i++ {
		ops = append(ops, diffOp{kind: ' ', line: oldLines[i], oldL: i + 1, newL: i + 1})
	}
	i, j := 0, 0
	for i < m && j < n {
		if midOld[i] == midNew[j] {
			ops = append(ops, diffOp{kind: ' ', line: midOld[i], oldL: prefix + i + 1, newL: prefix + j + 1})
			i++
			j++
		} else if dp[(i+1)*cols+j] >= dp[i*cols+j+1] {
			ops = append(ops, diffOp{kind: '-', line: midOld[i], oldL: prefix + i + 1, newL: prefix + j + 1})
			i++
		} else {
			ops = append(ops, diffOp{kind: '+', line: midNew[j], oldL: prefix + i + 1, newL: prefix + j + 1})
			j++
		}
	}
	for i < m {
		ops = append(ops, diffOp{kind: '-', line: midOld[i], oldL: prefix + i + 1, newL: prefix + j + 1})
		i++
	}
	for j < n {
		ops = append(ops, diffOp{kind: '+', line: midNew[j], oldL: prefix + i + 1, newL: prefix + j + 1})
		j++
	}
	trailEnd := min(len(oldLines), oldEnd+ctxLines)
	for k := 0; k < trailEnd-oldEnd; k++ {
		ops = append(ops, diffOp{kind: ' ', line: oldLines[oldEnd+k], oldL: oldEnd + k + 1, newL: newEnd + k + 1})
	}

	// Group changed ops into separate hunks with ±ctxLines.
	type hunkRange struct{ start, end int }
	var hunks []hunkRange
	for idx, op := range ops {
		if op.kind == ' ' {
			continue
		}
		hs := max(0, idx-ctxLines)
		he := min(len(ops), idx+ctxLines+1)
		if len(hunks) > 0 && hs <= hunks[len(hunks)-1].end {
			hunks[len(hunks)-1].end = max(hunks[len(hunks)-1].end, he)
		} else {
			hunks = append(hunks, hunkRange{start: hs, end: he})
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "--- %s\n+++ %s\n", rel, rel)
	for _, hr := range hunks {
		slice := ops[hr.start:hr.end]
		if len(slice) == 0 {
			continue
		}
		oStart, nStart := slice[0].oldL, slice[0].newL
		oCount, nCount := 0, 0
		for _, op := range slice {
			if op.kind != '+' {
				oCount++
			}
			if op.kind != '-' {
				nCount++
			}
		}
		fmt.Fprintf(&b, "@@ -%d,%d +%d,%d @@\n", oStart, oCount, nStart, nCount)
		for _, op := range slice {
			b.WriteByte(op.kind)
			b.WriteString(op.line)
			b.WriteByte('\n')
		}
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func buildSingleBlockDiff(rel string, oldLines, newLines []string, prefix, oldEnd, newEnd, ctxLines int) string {
	start := max(0, prefix-ctxLines)
	oStop := min(len(oldLines), oldEnd+ctxLines)
	nStop := min(len(newLines), newEnd+ctxLines)
	var b strings.Builder
	fmt.Fprintf(&b, "--- %s\n+++ %s\n@@ -%d,%d +%d,%d @@\n", rel, rel, start+1, oStop-start, start+1, nStop-start)
	for i := start; i < prefix; i++ {
		b.WriteByte(' ')
		b.WriteString(oldLines[i])
		b.WriteByte('\n')
	}
	const maxEmit = 40
	for i, emitted := prefix, 0; i < oldEnd; i++ {
		if emitted >= maxEmit {
			fmt.Fprintf(&b, "... (-%d more removed lines)\n", oldEnd-i)
			break
		}
		b.WriteByte('-')
		b.WriteString(oldLines[i])
		b.WriteByte('\n')
		emitted++
	}
	for i, emitted := prefix, 0; i < newEnd; i++ {
		if emitted >= maxEmit {
			fmt.Fprintf(&b, "... (+%d more added lines)\n", newEnd-i)
			break
		}
		b.WriteByte('+')
		b.WriteString(newLines[i])
		b.WriteByte('\n')
		emitted++
	}
	for i := oldEnd; i < oStop; i++ {
		b.WriteByte(' ')
		b.WriteString(oldLines[i])
		b.WriteByte('\n')
	}
	return strings.TrimSuffix(b.String(), "\n")
}
