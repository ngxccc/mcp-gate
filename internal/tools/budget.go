package tools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"
)

const (
	DefaultInlineBytes    = 8800
	DefaultBatchSliceStep = 4400
	DefaultBatchSliceCap  = 24000
	MaxInlineOverride     = 32000
	MaxSpillBytes         = 2 * 1024 * 1024
	SpillTTL              = 30 * time.Minute
	SpillMaxFiles         = 32
	SpillDirRel           = ".mcp-gate/spill"
)

// defaultReadSlicesBudget scales the default inline budget for multi-item
// read_slices batches so batching 2-6 files/ranges does not starve per-item
// context, while keeping single-item calls at DefaultInlineBytes.
func defaultReadSlicesBudget(itemCount int) int {
	if itemCount <= 1 {
		return DefaultInlineBytes
	}
	scaled := DefaultInlineBytes + (itemCount-1)*DefaultBatchSliceStep
	if scaled > DefaultBatchSliceCap {
		return DefaultBatchSliceCap
	}
	return scaled
}

type budgetOpts struct {
	maxBytes     int
	headTail     bool
	headRatio    float64
	spill        bool
	spillTag     string
	recoveryHint string
	hintFn       func(kept string) string
}

// cutUTF8LineBoundary truncates s to at most maxBytes on a valid UTF-8 rune
// boundary, preferring to break at a newline within the last 25% of the window.
func cutUTF8LineBoundary(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	if nl := strings.LastIndexByte(s[:cut], '\n'); nl > 0 && nl >= (cut*3)/4 {
		cut = nl
	}
	return s[:cut]
}

// tailUTF8LineBoundary returns the trailing slice of s of at most maxBytes on a
// valid UTF-8 rune boundary, preferring to start after a newline within the
// first 25% of the tail window.
func tailUTF8LineBoundary(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	start := len(s) - maxBytes
	for start < len(s) && (s[start]&0xC0) == 0x80 {
		start++
	}
	if start >= len(s) {
		return ""
	}
	tail := s[start:]
	if nl := strings.IndexByte(tail, '\n'); nl >= 0 && nl <= len(tail)/4 && nl+1 < len(tail) {
		tail = tail[nl+1:]
	}
	return tail
}

// foldHeadTail keeps the head and tail of s (preserving tail diagnostics such
// as compiler errors and test summaries) within maxBytes.
func foldHeadTail(s string, maxBytes int, headRatio float64) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	if maxBytes < 128 {
		return cutUTF8LineBoundary(s, maxBytes)
	}
	if headRatio <= 0 {
		headRatio = 0.25
	}
	if headRatio < 0.10 {
		headRatio = 0.10
	}
	if headRatio > 0.90 {
		headRatio = 0.90
	}

	const markerReserve = 68
	avail := maxBytes - markerReserve
	if avail < 32 {
		return cutUTF8LineBoundary(s, maxBytes)
	}
	headBudget := int(float64(avail) * headRatio)
	if headBudget < 16 {
		headBudget = 16
	}
	tailBudget := avail - headBudget
	if tailBudget < 16 {
		tailBudget = 16
		headBudget = avail - tailBudget
	}

	head := cutUTF8LineBoundary(s, headBudget)
	tail := tailUTF8LineBoundary(s, tailBudget)
	if len(head)+len(tail) >= len(s) {
		return s
	}
	mid := s[len(head) : len(s)-len(tail)]
	omittedBytes := len(mid)
	omittedLines := strings.Count(mid, "\n")
	marker := fmt.Sprintf("\n... [folded %d bytes / %d lines omitted] ...\n", omittedBytes, omittedLines)
	return head + marker + tail
}

func foldHeadTailCtx(ctx context.Context, s string, maxBytes int, headRatio float64) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	markTruncated(ctx)
	return foldHeadTail(s, maxBytes, headRatio)
}

func applyInlineBudget(ctx context.Context, r *Registry, s string, opts budgetOpts) string {
	maxBytes := opts.maxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultInlineBytes
	}
	if len(s) <= maxBytes {
		return s
	}
	markTruncated(ctx)

	var footer string
	if opts.spill && r != nil {
		if relPath, written, err := spillOutput(ctx, r, s, opts.spillTag); err == nil {
			footer = fmt.Sprintf("\n... [truncated; full %d B spilled to %s — inspect with read_slices]", written, relPath)
		} else {
			footer = fmt.Sprintf("\n... [truncated; %s]", err.Error())
		}
	} else if opts.recoveryHint != "" {
		footer = fmt.Sprintf("\n... [truncated; %s]", opts.recoveryHint)
	} else {
		footer = "\n... [truncated]"
	}

	innerBudget := maxBytes - len(footer)
	if innerBudget < 64 {
		return cutUTF8LineBoundary(s, maxBytes)
	}
	if opts.headTail {
		return foldHeadTail(s, innerBudget, opts.headRatio) + footer
	}
	kept := cutUTF8LineBoundary(s, innerBudget)
	if !opts.spill && opts.hintFn != nil {
		if dynamicHint := opts.hintFn(kept); dynamicHint != "" {
			footer = fmt.Sprintf("\n... [truncated; %s]", dynamicHint)
			if len(kept)+len(footer) > maxBytes {
				reBudget := maxBytes - len(footer)
				if reBudget < 64 {
					return cutUTF8LineBoundary(s, maxBytes)
				}
				kept = cutUTF8LineBoundary(s, reBudget)
			}
		}
	}
	return kept + footer
}

func spillOutput(ctx context.Context, r *Registry, content, tag string) (string, int, error) {
	ws, err := r.workspaceOf(ctx)
	if err != nil {
		return "", 0, err
	}
	if r.cfg.Snapshot().ReadOnly {
		return "", 0, errors.New("spill skipped: server is in read-only mode")
	}

	root, err := os.OpenRoot(ws.Path)
	if err != nil {
		return "", 0, fmt.Errorf("spill open workspace root: %w", err)
	}
	defer root.Close()

	if err := root.Mkdir(".mcp-gate", 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", 0, fmt.Errorf("spill mkdir .mcp-gate: %w", err)
	}
	if _, err := root.Stat(".mcp-gate/.gitignore"); errors.Is(err, fs.ErrNotExist) {
		if f, oerr := root.OpenFile(".mcp-gate/.gitignore", os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600); oerr == nil {
			_, _ = f.WriteString("*\n")
			_ = f.Close()
		}
	}
	if err := root.Mkdir(SpillDirRel, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", 0, fmt.Errorf("spill mkdir: %w", err)
	}

	pruneSpillDir(root, time.Now())

	payload := content
	if len(payload) > MaxSpillBytes {
		payload = cutUTF8LineBoundary(payload, MaxSpillBytes) + "\n... [spill capped at 2 MiB]\n"
	}

	cleanTag := sanitizeSpillTag(tag)
	var rnd [3]byte
	_, _ = rand.Read(rnd[:])
	name := fmt.Sprintf("%d-%s-%s.txt", time.Now().UnixMilli(), cleanTag, hex.EncodeToString(rnd[:]))
	relPath := SpillDirRel + "/" + name

	f, err := root.OpenFile(relPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", 0, fmt.Errorf("spill create: %w", err)
	}
	_, werr := f.WriteString(payload)
	cerr := f.Close()
	if werr != nil {
		_ = root.Remove(relPath)
		return "", 0, fmt.Errorf("spill write: %w", werr)
	}
	if cerr != nil {
		return "", 0, fmt.Errorf("spill close: %w", cerr)
	}
	return relPath, len(payload), nil
}

func pruneSpillDir(root *os.Root, now time.Time) {
	dir, err := root.Open(SpillDirRel)
	if err != nil {
		return
	}
	entries, err := dir.ReadDir(-1)
	_ = dir.Close()
	if err != nil {
		return
	}
	type spillEntry struct {
		name string
		mod  time.Time
	}
	var kept []spillEntry
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if now.Sub(info.ModTime()) > SpillTTL {
			_ = root.Remove(SpillDirRel + "/" + e.Name())
			continue
		}
		kept = append(kept, spillEntry{name: e.Name(), mod: info.ModTime()})
	}
	if len(kept) < SpillMaxFiles {
		return
	}
	slices.SortFunc(kept, func(a, b spillEntry) int {
		if a.mod.Before(b.mod) {
			return -1
		}
		if a.mod.After(b.mod) {
			return 1
		}
		return strings.Compare(a.name, b.name)
	})
	removeCount := len(kept) - (SpillMaxFiles - 1)
	for i := 0; i < removeCount && i < len(kept); i++ {
		_ = root.Remove(SpillDirRel + "/" + kept[i].name)
	}
}

func sanitizeSpillTag(tag string) string {
	var b strings.Builder
	for i := 0; i < len(tag) && b.Len() < 24; i++ {
		c := tag[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return "out"
	}
	return b.String()
}
