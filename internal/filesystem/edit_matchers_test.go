package filesystem

import "testing"

func TestEditMatcherStrategies(t *testing.T) {
	cases := []struct{ name, content, search, replacement, want, strategy string }{
		{"exact", "alpha beta", "alpha", "A", "A beta", "exact"},
		{"quotes", "say “hello”", "say \"hello\"", `say "goodbye"`, "say “goodbye”", "quote_normalized"},
		{"line numbers", "alpha\nbeta", "1\talpha\n2\tbeta", "done", "done", "line_number_prefix_stripped"},
		{"escape", "alpha\nbeta", `alpha\nbeta`, `changed\nline`, "changed\nline", "escape_normalized"},
		{"unicode", "value 中文", `value \u4e2d\u6587`, "done", "done", "unicode_escape_normalized"},
		{"trimmed", "  first\n    second", "first\nsecond", "done", "done", "line_trimmed"},
		{"anchors", "start\nabcdefghij\nend", "start\nabcdefghiX\nend", "done", "done", "block_anchor"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, err := FindEditMatch(tc.content, tc.search, false)
			if err != nil {
				t.Fatal(err)
			}
			if m.Strategy != tc.strategy {
				t.Fatalf("strategy %s", m.Strategy)
			}
			if got := m.Replace(tc.content, tc.replacement); got != tc.want {
				t.Fatalf("replacement: %q", got)
			}
		})
	}
	if spans := blockSpans("  a\n    b", "a\n  b", "indentation_flexible"); len(spans) != 1 {
		t.Fatalf("indentation matches: %d", len(spans))
	}
}
func TestEditMatcherAmbiguityAndReplaceAll(t *testing.T) {
	if _, err := FindEditMatch("  a\n  b\n  a\n  b", "a\nb", false); err == nil {
		t.Fatal("ambiguous trimmed match accepted")
	}
	if _, err := FindEditMatch("  a\n  b\n  a\n  b", "a\nb", true); err == nil {
		t.Fatal("broad matcher accepted replace_all")
	}
	m, err := FindEditMatch("“a” and “a”", `"a"`, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Replace("“a” and “a”", `"b"`); got != "“b” and “b”" {
		t.Fatalf("unexpected replacement: %q", got)
	}
}
