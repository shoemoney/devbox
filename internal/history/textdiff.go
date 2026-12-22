package history

import (
	"bytes"
	"fmt"
	"strings"
	"unicode/utf8"
)

// MaxTextBytes is the largest file (per side) that gets a content diff.
const MaxTextBytes = 1 << 20

const maxCells = 4_000_000 // bounds the line-matching table (16 MiB)

// IsBinary reports whether b should not be printed as text.
func IsBinary(b []byte) bool { return bytes.IndexByte(b, 0) >= 0 || !utf8.Valid(b) }

// Unified returns a unified diff with three lines of context; "" if a equals b.
// ok is false when the changed region is too large to match line by line.
func Unified(oldName, newName string, a, b []byte) (string, bool) {
	if bytes.Equal(a, b) {
		return "", true
	}
	x, y := lines(a), lines(b)
	head := 0
	for head < len(x) && head < len(y) && x[head] == y[head] {
		head++
	}
	tail := 0
	for tail < len(x)-head && tail < len(y)-head && x[len(x)-1-tail] == y[len(y)-1-tail] {
		tail++
	}
	mx, my := x[head:len(x)-tail], y[head:len(y)-tail]
	if int64(len(mx)+1)*int64(len(my)+1) > maxCells {
		return "", false
	}
	// Longest common subsequence of the changed middle, filled from the end.
	w := len(my) + 1
	table := make([]int32, (len(mx)+1)*w)
	for i := len(mx) - 1; i >= 0; i-- {
		for j := len(my) - 1; j >= 0; j-- {
			if mx[i] == my[j] {
				table[i*w+j] = table[(i+1)*w+j+1] + 1
			} else {
				table[i*w+j] = max(table[(i+1)*w+j], table[i*w+j+1])
			}
		}
	}
	type op struct {
		kind byte
		text string
	}
	var ops []op
	for _, l := range x[:head] {
		ops = append(ops, op{' ', l})
	}
	i, j := 0, 0
	for i < len(mx) || j < len(my) {
		switch {
		case i < len(mx) && j < len(my) && mx[i] == my[j]:
			ops = append(ops, op{' ', mx[i]})
			i, j = i+1, j+1
		case i < len(mx) && (j == len(my) || table[(i+1)*w+j] >= table[i*w+j+1]):
			ops = append(ops, op{'-', mx[i]})
			i++
		default:
			ops = append(ops, op{'+', my[j]})
			j++
		}
	}
	for _, l := range x[len(x)-tail:] {
		ops = append(ops, op{' ', l})
	}

	const context = 3
	var out strings.Builder
	fmt.Fprintf(&out, "--- %s\n+++ %s\n", oldName, newName)
	oldLine, newLine := 0, 0 // lines consumed before ops[pos]
	pos := 0
	for pos < len(ops) {
		change := pos
		for change < len(ops) && ops[change].kind == ' ' {
			change++
		}
		if change == len(ops) {
			break
		}
		start := max(pos, change-context)
		end, same := change, 0
		for end < len(ops) && same <= 2*context {
			if ops[end].kind == ' ' {
				same++
			} else {
				same = 0
			}
			end++
		}
		end -= max(0, same-context)
		oldLine += start - pos
		newLine += start - pos
		oc, nc := 0, 0
		for _, o := range ops[start:end] {
			if o.kind != '+' {
				oc++
			}
			if o.kind != '-' {
				nc++
			}
		}
		fmt.Fprintf(&out, "@@ -%s +%s @@\n", span(oldLine, oc), span(newLine, nc))
		for _, o := range ops[start:end] {
			out.WriteByte(o.kind)
			out.WriteString(o.text)
			if !strings.HasSuffix(o.text, "\n") {
				out.WriteString("\n\\ No newline at end of file\n")
			}
		}
		oldLine += oc
		newLine += nc
		pos = end
	}
	return out.String(), true
}

func span(before, count int) string {
	if count == 0 {
		return fmt.Sprintf("%d,0", before)
	}
	return fmt.Sprintf("%d,%d", before+1, count)
}

func lines(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	out := strings.SplitAfter(string(b), "\n")
	if out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}
