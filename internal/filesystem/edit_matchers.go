package filesystem

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
)

type editSpan struct{ start, end int }
type EditMatch struct {
	Strategy string
	spans    []editSpan
}

type EditHunk struct {
	Line    int    `json:"line"`
	Removed string `json:"removed"`
	Added   string `json:"added"`
}

func exactSpans(content, search string) []editSpan {
	var spans []editSpan
	if search == "" {
		return spans
	}
	for start := 0; start <= len(content)-len(search); {
		i := strings.Index(content[start:], search)
		if i < 0 {
			break
		}
		i += start
		spans = append(spans, editSpan{i, i + len(search)})
		start = i + len(search)
	}
	return spans
}
func quoteRune(r rune) rune {
	switch r {
	case '‘', '’':
		return '\''
	case '“', '”':
		return '"'
	}
	return r
}
func quoteSpans(content, search string) []editSpan {
	var normalized strings.Builder
	offsets := []int{}
	for i, r := range content {
		offsets = append(offsets, i)
		normalized.WriteRune(quoteRune(r))
	}
	offsets = append(offsets, len(content))
	normal := normalized.String()
	var needle strings.Builder
	for _, r := range search {
		needle.WriteRune(quoteRune(r))
	}
	ns := needle.String()
	byteToRune := make(map[int]int)
	index := 0
	for i := range normal {
		byteToRune[i] = index
		index++
	}
	byteToRune[len(normal)] = index
	var out []editSpan
	for _, span := range exactSpans(normal, ns) {
		start, ok := byteToRune[span.start]
		end, ok2 := byteToRune[span.end]
		if ok && ok2 {
			out = append(out, editSpan{offsets[start], offsets[end]})
		}
	}
	return out
}

var linePrefix = regexp.MustCompile(`^\d+(?:\t|: )`)

func stripLineNumbers(search string) string {
	lines := strings.Split(search, "\n")
	for i, line := range lines {
		prefix := linePrefix.FindString(line)
		if prefix == "" {
			return search
		}
		lines[i] = line[len(prefix):]
	}
	return strings.Join(lines, "\n")
}
func unescapeVisible(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case 'n':
				out.WriteByte('\n')
				i++
				continue
			case 't':
				out.WriteByte('\t')
				i++
				continue
			case 'r':
				out.WriteByte('\r')
				i++
				continue
			case '\\', '"', '\'', '`', '$':
				out.WriteByte(s[i+1])
				i++
				continue
			}
		}
		out.WriteByte(s[i])
	}
	return out.String()
}
func unescapeUnicode(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '\\' && i+1 < len(s) && s[i+1] == '\\' {
			out.WriteString(s[i : i+2])
			i += 2
			continue
		}
		if i+6 <= len(s) && s[i:i+2] == `\u` {
			if n, e := strconv.ParseUint(s[i+2:i+6], 16, 16); e == nil {
				r := rune(n)
				i += 6
				if r >= 0xD800 && r <= 0xDBFF && i+6 <= len(s) && s[i:i+2] == `\u` {
					if low, e := strconv.ParseUint(s[i+2:i+6], 16, 16); e == nil && low >= 0xDC00 && low <= 0xDFFF {
						r = utf16.DecodeRune(r, rune(low))
						i += 6
					}
				}
				if r >= 0xD800 && r <= 0xDFFF {
					out.WriteString(s[i-6 : i])
					continue
				}
				out.WriteRune(r)
				continue
			}
		}
		out.WriteByte(s[i])
		i++
	}
	return out.String()
}
func commonIndent(lines []string) string {
	minIndent := -1
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		n := len(line) - len(strings.TrimLeft(line, " \t"))
		if minIndent < 0 || n < minIndent {
			minIndent = n
		}
	}
	if minIndent < 0 {
		return strings.Join(lines, "\n")
	}
	out := make([]string, len(lines))
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			out[i] = line
		} else {
			out[i] = line[minIndent:]
		}
	}
	return strings.Join(out, "\n")
}
func similarity(a, b string) float64 {
	x, y := []rune(strings.TrimSpace(a)), []rune(strings.TrimSpace(b))
	if len(x) > 4096 || len(y) > 4096 {
		return 0
	}
	n := max(len(x), len(y))
	if n == 0 {
		return 1
	}
	prev := make([]int, len(y)+1)
	for i := range prev {
		prev[i] = i
	}
	for i, ar := range x {
		cur := make([]int, len(y)+1)
		cur[0] = i + 1
		for j, br := range y {
			cost := 0
			if ar != br {
				cost = 1
			}
			cur[j+1] = min(prev[j+1]+1, cur[j]+1, prev[j]+cost)
		}
		prev = cur
	}
	return 1 - float64(prev[len(y)])/float64(n)
}
func blockSpans(content, search, strategy string) []editSpan {
	lines := strings.Split(content, "\n")
	query := strings.Split(search, "\n")
	if len(query) > 0 && query[len(query)-1] == "" {
		query = query[:len(query)-1]
	}
	if len(query) == 0 || (strategy == "indentation_flexible" && len(query) < 2) || (strategy == "block_anchor" && len(query) < 3) {
		return nil
	}
	offsets := make([]int, len(lines))
	for i := 1; i < len(lines); i++ {
		offsets[i] = offsets[i-1] + len(lines[i-1]) + 1
	}
	var spans []editSpan
	for i := 0; i+len(query) <= len(lines); i++ {
		block := lines[i : i+len(query)]
		match := false
		switch strategy {
		case "line_trimmed":
			match = true
			for j := range query {
				if strings.TrimSpace(query[j]) != strings.TrimSpace(block[j]) {
					match = false
					break
				}
			}
		case "indentation_flexible":
			match = commonIndent(query) == commonIndent(block)
		case "block_anchor":
			if strings.TrimSpace(query[0]) == strings.TrimSpace(block[0]) && strings.TrimSpace(query[len(query)-1]) == strings.TrimSpace(block[len(block)-1]) {
				score := 0.0
				for j := 1; j < len(query)-1; j++ {
					score += similarity(block[j], query[j])
				}
				match = score/float64(len(query)-2) >= 0.8
			}
		}
		if match {
			end := offsets[i+len(query)-1] + len(block[len(block)-1])
			spans = append(spans, editSpan{offsets[i], end})
		}
	}
	return spans
}

// FindEditMatch applies conservative fallbacks in order and rejects ambiguity.
func FindEditMatch(content, search string, replaceAll bool) (EditMatch, error) {
	strategies := []string{"exact", "quote_normalized", "line_number_prefix_stripped", "escape_normalized", "unicode_escape_normalized", "line_trimmed", "indentation_flexible", "block_anchor"}
	for _, strategy := range strategies {
		var spans []editSpan
		switch strategy {
		case "exact":
			spans = exactSpans(content, search)
		case "quote_normalized":
			spans = quoteSpans(content, search)
		case "line_number_prefix_stripped":
			v := stripLineNumbers(search)
			if v != search {
				spans = exactSpans(content, v)
			}
		case "escape_normalized":
			v := unescapeVisible(search)
			if v != search {
				spans = exactSpans(content, v)
			}
		case "unicode_escape_normalized":
			v := unescapeUnicode(search)
			if v != search {
				spans = exactSpans(content, v)
			}
		default:
			if !replaceAll {
				spans = blockSpans(content, search, strategy)
			}
		}
		if len(spans) > 0 {
			if len(spans) > 1 && !replaceAll {
				return EditMatch{}, errors.New("old_string is not unique in the file. Provide more surrounding context or set replace_all to true.")
			}
			return EditMatch{Strategy: strategy, spans: spans}, nil
		}
	}
	return EditMatch{}, errors.New("old_string was not found")
}
func curlyReplacement(actual, replacement string) string {
	single := strings.ContainsAny(actual, "‘’")
	double := strings.ContainsAny(actual, "“”")
	chars := []rune(replacement)
	for i, r := range chars {
		if (r != '\'' || !single) && (r != '"' || !double) {
			continue
		}
		opening := i == 0
		if i > 0 {
			opening = strings.ContainsRune(" \t\n\r([{—–", chars[i-1])
		}
		if r == '\'' && i > 0 && i+1 < len(chars) && unicode.IsLetter(chars[i-1]) && unicode.IsLetter(chars[i+1]) {
			opening = false
		}
		if r == '\'' {
			if opening {
				chars[i] = '‘'
			} else {
				chars[i] = '’'
			}
		} else {
			if opening {
				chars[i] = '“'
			} else {
				chars[i] = '”'
			}
		}
	}
	return string(chars)
}
func (m EditMatch) Replace(content, replacement string) string {
	if m.Strategy == "escape_normalized" {
		replacement = unescapeVisible(replacement)
	}
	var out strings.Builder
	last := 0
	for _, span := range m.spans {
		out.WriteString(content[last:span.start])
		value := replacement
		if m.Strategy == "quote_normalized" {
			value = curlyReplacement(content[span.start:span.end], value)
		}
		out.WriteString(value)
		last = span.end
	}
	out.WriteString(content[last:])
	return out.String()
}

// Hunks describes the exact fragments used by Replace for audit purposes.
func (m EditMatch) Hunks(content, replacement string) []EditHunk {
	if m.Strategy == "escape_normalized" {
		replacement = unescapeVisible(replacement)
	}
	var hunks []EditHunk
	for _, span := range m.spans {
		if len(hunks) == 20 {
			break
		}
		actual := content[span.start:span.end]
		added := replacement
		if m.Strategy == "quote_normalized" {
			added = curlyReplacement(actual, added)
		}
		hunks = append(hunks, EditHunk{Line: strings.Count(content[:span.start], "\n") + 1, Removed: actual, Added: added})
	}
	return hunks
}
