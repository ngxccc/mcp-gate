package security

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// ParseArgv splits a command string into executable + arguments without invoking a shell.
// Unquoted shell operators (|, ;, &&, ||, >, <, `, $() are rejected in allowlist mode.
func ParseArgv(command string) ([]string, error) {
	s := strings.TrimSpace(command)
	if s == "" {
		return nil, errors.New("empty command")
	}
	var args []string
	var cur strings.Builder
	inToken := false
	quote := byte(0)

	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == '\\' && quote == '"' && i+1 < len(s) {
				next := s[i+1]
				if next == '"' || next == '\\' || next == '$' || next == '`' {
					cur.WriteByte(next)
					i++
					continue
				}
			}
			if c == quote {
				quote = 0
				continue
			}
			cur.WriteByte(c)
			inToken = true
			continue
		}

		switch c {
		case '\'', '"':
			quote = c
			inToken = true
		case '\\':
			if i+1 < len(s) {
				cur.WriteByte(s[i+1])
				inToken = true
				i++
			} else {
				return nil, errors.New("trailing backslash in command")
			}
		case ' ', '\t', '\n', '\r':
			if inToken {
				args = append(args, cur.String())
				cur.Reset()
				inToken = false
			}
		case '|', ';', '&', '>', '<', '`':
			return nil, fmt.Errorf("shell operator %q is blocked in allowlist mode (enable Raw Shell in dashboard if you need pipelines/redirection)", string(c))
		case '$':
			if i+1 < len(s) && s[i+1] == '(' {
				return nil, errors.New("command substitution $() is blocked in allowlist mode")
			}
			cur.WriteByte(c)
			inToken = true
		default:
			cur.WriteByte(c)
			inToken = true
		}
	}
	if quote != 0 {
		return nil, errors.New("unclosed quote in command")
	}
	if inToken {
		args = append(args, cur.String())
	}
	if len(args) == 0 {
		return nil, errors.New("empty command")
	}
	return args, nil
}

// ValidateAllowlistCommand checks that argv[0] is on the executable allowlist and
// blocks known flag-based code execution escapes for inspection tools when jailed.
func ValidateAllowlistCommand(argv []string, allowed []string, jailEnabled bool) (string, []string, error) {
	if len(argv) == 0 {
		return "", nil, errors.New("empty command")
	}
	prog := argv[0]
	args := slices.Clone(argv[1:])

	// Reject explicit relative or arbitrary absolute paths to prevent shadowing.
	if strings.ContainsRune(prog, '/') || strings.ContainsRune(prog, '\\') {
		return "", nil, fmt.Errorf("executable path %q is blocked in allowlist mode; pass bare command name (e.g. \"go\", \"git\", \"rg\")", prog)
	}
	base := filepath.Base(prog)
	if !slices.Contains(allowed, base) {
		return "", nil, fmt.Errorf("command %q is not in allowlist (%s). Add it in the mcp-gate dashboard or enable Raw Shell", base, strings.Join(allowed, ", "))
	}

	if jailEnabled {
		switch base {
		case "git":
			for _, a := range args {
				if a == "-c" || strings.HasPrefix(a, "-c") ||
					strings.HasPrefix(a, "--exec-path") ||
					strings.HasPrefix(a, "--upload-pack") ||
					strings.HasPrefix(a, "--receive-pack") ||
					strings.HasPrefix(a, "--git-dir") ||
					strings.HasPrefix(a, "--work-tree") {
					return "", nil, fmt.Errorf("git flag %q is blocked in allowlist mode while folder jail is on", a)
				}
			}
			safePrefix := make([]string, 0, 7+len(args))
			safePrefix = append(safePrefix, "--no-pager", "-c", "core.pager=cat", "-c", "core.fsmonitor=false", "-c", "diff.external=")
			args = append(safePrefix, args...)
		case "rg":
			for _, a := range args {
				if a == "--pre" || strings.HasPrefix(a, "--pre=") || a == "--pre-glob" || strings.HasPrefix(a, "--pre-glob=") {
					return "", nil, fmt.Errorf("rg flag %q is blocked in allowlist mode", a)
				}
			}
		case "find":
			for _, a := range args {
				switch a {
				case "-exec", "-execdir", "-ok", "-okdir", "-delete", "-fprint", "-fprint0", "-fprintf", "-fls":
					return "", nil, fmt.Errorf("find flag %q is blocked in allowlist mode", a)
				}
			}
		}
	}
	return base, args, nil
}
