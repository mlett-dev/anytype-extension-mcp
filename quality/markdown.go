package quality

import (
	"strings"
	"unicode"
)

// MarkdownEquivalent accounts for the exporter adding trailing spaces and
// dropping paragraph separator lines. Code blocks keep their exact whitespace;
// visible text and formatting markers outside them must still match.
func MarkdownEquivalent(a, b string) bool { return canonicalMarkdown(a) == canonicalMarkdown(b) }
func canonicalMarkdown(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	out := []string{}
	fence := ""
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			mark := trimmed[:3]
			out = append(out, strings.TrimRightFunc(line, unicode.IsSpace))
			if fence == "" {
				fence = mark
			} else if fence == mark {
				fence = ""
			}
			continue
		}
		if fence != "" {
			out = append(out, line)
			continue
		}
		line = strings.TrimRightFunc(line, unicode.IsSpace)
		if strings.TrimSpace(line) == "" {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}
