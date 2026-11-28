// Package diagnosis explains stored errors: it collects the evidence around
// an error, checks it against known fault patterns, asks a language model
// for the likely root cause and a fix, and saves the answer.
//
// It only explains and suggests. It never changes code, restarts a service
// or touches the monitored application.
package diagnosis

import (
	"regexp"
	"strings"
)

const hidden = "[hidden]"

// secretPatterns find secrets that apps sometimes put in error messages,
// stack traces and attributes. They are replaced before anything is sent
// to a language model.
var secretPatterns = []struct {
	re   *regexp.Regexp
	with string
}{
	// AIDevOps project keys.
	{regexp.MustCompile(`aidv_(live|test)_[A-Za-z0-9]+`), hidden},
	// PEM private keys.
	{regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`), hidden},
	// JSON Web Tokens (three base64url parts).
	{regexp.MustCompile(`eyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}`), hidden},
	// "Bearer <token>" in headers.
	{regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._~+/=-]{8,}`), "${1}" + hidden},
	// user:password@ inside connection strings (mongodb://, postgres://, …).
	{regexp.MustCompile(`(://[^:/@\s]+:)[^@\s]+@`), "${1}" + hidden + "@"},
	// AWS access key ids.
	{regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`), hidden},
	// password=…, api_key: "…", token=… and similar pairs.
	{regexp.MustCompile(`(?i)\b(password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|authorization|cookie)("?\s*[:=]\s*"?)[^\s"',;&]+`), "${1}${2}" + hidden},
}

// secretKey reports whether an attribute name suggests its value is secret.
var secretKey = regexp.MustCompile(`(?i)(password|passwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|authorization|cookie|credential)`)

// Redact replaces secrets in text with "[hidden]".
func Redact(text string) string {
	for _, p := range secretPatterns {
		text = p.re.ReplaceAllString(text, p.with)
	}
	return text
}

// RedactAttributes returns a copy of attrs with secret-looking keys hidden
// and secrets inside string values replaced.
func RedactAttributes(attrs map[string]any) map[string]any {
	out := make(map[string]any, len(attrs))
	for k, v := range attrs {
		switch {
		case secretKey.MatchString(k):
			out[k] = hidden
		case isString(v):
			out[k] = Redact(v.(string))
		default:
			out[k] = v
		}
	}
	return out
}

func isString(v any) bool { _, ok := v.(string); return ok }

// cut shortens text to at most n bytes on a rune boundary, marking the cut.
func cut(text string, n int) string {
	if len(text) <= n {
		return text
	}
	cutAt := n
	for cutAt > 0 && !isRuneStart(text[cutAt]) {
		cutAt--
	}
	return strings.TrimSpace(text[:cutAt]) + " …[cut]"
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }
