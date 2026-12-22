// Package ignore implements a .devignore matcher with gitignore-compatible
// semantics (last-match-wins, negation, anchoring, ** globbing).
package ignore

import (
	"regexp"
	"strings"
)

// Matcher matches forward-slash paths (relative to the project root) against a
// compiled set of .devignore patterns.
type Matcher struct {
	rules []rule
	tree  *tree
}

type rule struct {
	re      *regexp.Regexp
	negate  bool
	dirOnly bool
}

// Defaults are common regenerable / VCS directories that almost never belong in
// a sync share. Opt-in via settings.sync.ignore_defaults (off by default, so
// existing shares don't silently change what they sync). Gitignore syntax —
// trailing slash = directory-only — fed through the same --exclude layering.
var Defaults = []string{
	".git/",
	"node_modules/",
	".venv/",
	"__pycache__/",
	"target/", // rust/java build output
	"dist/",
	"build/",
	".next/",
	".DS_Store",
}

// WithDefaults is a mount's device-local excludes under `[sync] ignore_defaults`.
// Every command and the daemon build their rules through it, or one of them
// would delete what the others leave alone.
func WithDefaults(exclude []string, ignoreDefaults bool) []string {
	out := append([]string{}, exclude...)
	if ignoreDefaults {
		out = append(out, Defaults...)
	}
	return out
}

// Compile parses the lines of a .devignore file into a Matcher (case-sensitive,
// matching gitignore semantics).
func Compile(patterns []string) (*Matcher, error) { return compile(patterns, false) }

// CompileFold is like Compile but matches case-insensitively. It exists for the
// secret guard: on case-insensitive filesystems (macOS/Windows) a file literally
// named .ENV / KEY.PEM / ID_RSA is the same secret as .env / key.pem / id_rsa and
// must also be blocked. .devignore keeps using Compile (case-sensitive).
func CompileFold(patterns []string) (*Matcher, error) { return compile(patterns, true) }

func compile(patterns []string, fold bool) (*Matcher, error) {
	m := &Matcher{}
	for _, p := range patterns {
		r, ok, err := compilePattern(p, fold)
		if err != nil {
			return nil, err
		}
		if ok {
			m.rules = append(m.rules, r)
		}
	}
	return m, nil
}

func compilePattern(line string, fold bool) (rule, bool, error) {
	// Strip CRLF line endings; leading whitespace remains literal.
	line = strings.TrimSuffix(line, "\r")
	// Only unescaped spaces are stripped; tabs are literal in gitignore.
	for strings.HasSuffix(line, " ") {
		n := 0
		for i := len(line) - 2; i >= 0 && line[i] == '\\'; i-- {
			n++
		}
		if n%2 == 1 {
			break
		}
		line = line[:len(line)-1]
	}
	if line == "" || strings.HasPrefix(line, "#") {
		return rule{}, false, nil
	}

	var r rule
	if strings.HasPrefix(line, "!") {
		r.negate = true
		line = line[1:]
	}
	if line == "" {
		return rule{}, false, nil
	}
	if strings.HasSuffix(line, "/") {
		r.dirOnly = true
		line = strings.TrimSuffix(line, "/")
	}

	// A pattern is anchored to root if it contains a (non-trailing) slash or
	// has a leading slash; otherwise a bare name matches at any depth.
	anchored := strings.Contains(line, "/")
	line = strings.TrimPrefix(line, "/")

	expr := buildRegex(line, anchored)
	if fold {
		expr = "(?i)" + expr // case-insensitive match (secret guard only)
	}
	re, err := regexp.Compile(expr)
	// Git treats malformed glob patterns as nonmatches, not a fatal file error.
	if err != nil {
		return rule{}, false, nil
	}
	r.re = re
	return r, true, nil
}

// buildRegex translates a gitignore glob into an anchored regexp matching a
// whole path. When unanchored, the pattern may begin at any path segment.
func buildRegex(glob string, anchored bool) string {
	var b strings.Builder
	b.WriteString("(?s)^")
	if anchored {
		b.WriteString(globToRegex(byteString(glob)))
	} else {
		// Bare name: match at root or after any "/".
		b.WriteString("(?:.*/)?")
		b.WriteString(globToRegex(byteString(glob)))
	}
	b.WriteString("$")
	return b.String()
}

// globToRegex converts gitignore glob metacharacters to a regexp fragment.
//   - `**` spans segments (including slashes)
//   - `*` matches within a single segment (no slash)
//   - `?` matches one non-slash char
func globToRegex(g string) string {
	var b strings.Builder
	for i := 0; i < len(g); i++ {
		switch c := g[i]; c {
		case '\\':
			if i+1 >= len(g) {
				b.WriteString("a^")
				break
			}
			i++
			b.WriteString(regexp.QuoteMeta(g[i : i+1]))
		case '*':
			j := i
			for j < len(g) && g[j] == '*' {
				j++
			}
			if j-i >= 2 && (i == 0 || g[i-1] == '/') && (j == len(g) || g[j] == '/') {
				if j < len(g) {
					b.WriteString("(?:.*/)?")
					j++
				} else {
					b.WriteString(".*")
				}
			} else {
				b.WriteString("[^/]*")
			}
			i = j - 1
		case '?':
			b.WriteString("[^/]")
		case '[':
			j := i + 1
			if j < len(g) && (g[j] == '!' || g[j] == '^') {
				j++
			}
			if j < len(g) && g[j] == ']' {
				j++
			}
			for j < len(g) && g[j] != ']' {
				if g[j] == '\\' && j+1 < len(g) {
					j += 2
					continue
				}
				if g[j] == '[' && j+1 < len(g) && g[j+1] == ':' {
					if k := strings.Index(g[j+2:], ":]"); k >= 0 {
						j += k + 4
						continue
					}
				}
				j++
			}
			if j == len(g) {
				b.WriteString("a^")
				break
			}
			cls := g[i+1 : j]
			if strings.HasPrefix(cls, "!") {
				cls = "^" + cls[1:]
			}
			// Enumerate the byte class once at compile time. A bracket class
			// can never consume a path separator, even if a range includes /.
			var class strings.Builder
			for k := 0; k < len(cls); k++ {
				if cls[k] == '\\' && k+1 < len(cls) {
					k++
					if strings.ContainsRune("-]^\\", rune(cls[k])) {
						class.WriteByte('\\')
					}
					class.WriteByte(cls[k])
				} else {
					class.WriteByte(cls[k])
				}
			}
			cr, err := regexp.Compile("^[" + class.String() + "]$")
			if err != nil {
				b.WriteString("a^")
			} else {
				b.WriteString("(?:")
				first := true
				for v := 0; v < 256; v++ {
					c := string(rune(v))
					if v != '/' && cr.MatchString(c) {
						if !first {
							b.WriteByte('|')
						}
						first = false
						b.WriteString(regexp.QuoteMeta(c))
					}
				}
				if first {
					b.WriteString("a^")
				}
				b.WriteByte(')')
			}
			i = j
		default:
			b.WriteString(regexp.QuoteMeta(g[i : i+1]))
		}
	}
	return b.String()
}

// Match reports whether path (forward-slash, relative to root) is ignored.
// isDir indicates whether path is a directory.
func (m *Matcher) Match(path string, isDir bool) bool {
	path = strings.Trim(path, "/")
	if m.tree != nil {
		return m.tree.match(path, isDir)
	}

	// .devbox and other unsafe paths are always ignored.
	if path != "" && path != "." && CheckPath(path) != nil {
		return true
	}

	// A path is ignored if itself matches, or if any ancestor directory is
	// ignored (last-match-wins is evaluated per candidate path).
	if m.matchOne(path, isDir) {
		return true
	}
	segs := strings.Split(path, "/")
	for i := 1; i < len(segs); i++ {
		if m.matchOne(strings.Join(segs[:i], "/"), true) {
			return true
		}
	}
	return false
}

// matchOne applies last-match-wins to a single path (no ancestor walking).
func (m *Matcher) matchOne(path string, isDir bool) bool {
	ignored := false
	for _, r := range m.rules {
		if r.dirOnly && !isDir {
			continue
		}
		if r.re.MatchString(byteString(path)) {
			ignored = !r.negate
		}
	}
	return ignored
}

// Git wildmatch consumes bytes, including for ? and bracket classes. Encoding
// each byte as a rune lets Go regexp preserve those semantics for UTF-8 names.
// ASCII paths (the common case) require no allocation.
func byteString(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] >= 128 {
			var b strings.Builder
			b.Grow(len(s) * 2)
			for j := 0; j < len(s); j++ {
				b.WriteRune(rune(s[j]))
			}
			return b.String()
		}
	}
	return s
}
