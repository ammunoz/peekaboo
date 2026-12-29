// Package crash computes stable crash fingerprints from error reports.
package crash

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
)

const maxFrames = 5

var (
	// lineCol matches ":123", ":123:45" style line/column suffixes.
	lineCol = regexp.MustCompile(`:\d+(?::\d+)?\b`)
	// colonLine matches "line 123" or "(123)" style line references.
	lineWord = regexp.MustCompile(`(?i)\bline\s+\d+\b`)
	// pathRe matches Unix-like or Windows-like file paths (at least one slash/backslash).
	pathRe = regexp.MustCompile(`(?:[A-Za-z]:[\\/]|/)[^\s'":,()]+(?:[\\/][^\s'":,()]+)*`)
	// hexRe matches 0x-prefixed or long hex strings.
	hexRe = regexp.MustCompile(`(?i)\b(?:0x[0-9a-f]+|[0-9a-f]{8,})\b`)
	// numRe matches decimal / float numbers.
	numRe = regexp.MustCompile(`\d+(?:\.\d+)?`)
	// wsRe collapses whitespace.
	wsRe = regexp.MustCompile(`\s+`)
)

// Fingerprint returns a stable 16-hex-character SHA-256 digest of the crash
// identity: scope, error type, the top 5 stack frames reduced to function+file
// (no line numbers), and the message with volatile values templated out.
func Fingerprint(scope, errorType string, frames []string, message string) string {
	var b strings.Builder
	b.WriteString(strings.ToLower(strings.TrimSpace(scope)))
	b.WriteByte('\n')
	b.WriteString(strings.ToLower(strings.TrimSpace(errorType)))
	b.WriteByte('\n')

	// Keep the first five non-empty frames, normalised.
	kept := 0
	for _, f := range frames {
		if kept >= maxFrames {
			break
		}
		nf := NormalizeFrame(f)
		if nf == "" {
			continue
		}
		b.WriteString(nf)
		b.WriteByte('\n')
		kept++
	}
	b.WriteString(TemplateMessage(message))

	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])[:16]
}

// NormalizeFrame reduces one stack frame to function + file, stripping line
// and column numbers and surrounding decoration.
func NormalizeFrame(frame string) string {
	f := strings.TrimSpace(frame)
	if f == "" {
		return ""
	}
	// Drop common "at " / "in " prefixes.
	for _, prefix := range []string{"at ", "in "} {
		if strings.HasPrefix(f, prefix) {
			f = strings.TrimSpace(strings.TrimPrefix(f, prefix))
		}
	}
	f = lineWord.ReplaceAllString(f, "")
	f = lineCol.ReplaceAllString(f, "")
	// Remove call-site decorations like " (C)" or trailing punctuation.
	f = strings.TrimSpace(f)
	f = strings.TrimRight(f, " ;,")
	// Collapse runs of whitespace.
	// Parentheses and brackets around the file location carry no meaning.
	f = strings.NewReplacer("(", " ", ")", " ", "[", " ", "]", " ").Replace(f)
	f = wsRe.ReplaceAllString(f, " ")
	return strings.TrimSpace(f)
}

// TemplateMessage turns a concrete error message into a stable template by
// removing numbers, hex values, paths and whitespace runs.
func TemplateMessage(message string) string {
	m := strings.TrimSpace(message)
	if m == "" {
		return ""
	}
	m = pathRe.ReplaceAllString(m, "<path>")
	m = hexRe.ReplaceAllString(m, "<hex>")
	m = numRe.ReplaceAllString(m, "<n>")
	m = wsRe.ReplaceAllString(m, " ")
	// Truncate very long messages so hashing stays bounded.
	if len(m) > 512 {
		m = m[:512]
	}
	return m
}

// Title builds a short human-readable title for an error group.
func Title(errorType, message string) string {
	t := strings.TrimSpace(errorType)
	if t == "" {
		t = "error"
	}
	msg := strings.TrimSpace(message)
	if msg == "" {
		return t
	}
	if len(msg) > 120 {
		msg = msg[:120] + "…"
	}
	return t + ": " + msg
}
