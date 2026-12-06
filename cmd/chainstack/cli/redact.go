package cli

import (
	"bytes"
	"cmp"
	"io"
	"slices"
	"strings"
	"sync"
)

// redacted replaces a secret in output. It's added after formatting, so it
// has nothing a format acts on: no < and >, which markdown renderers drop as a
// tag, and no [ ], which YAML reads as a list.
const redacted = "(redacted)"

// minSecretPart is the shortest part of a key after its dot that's redacted on
// its own: shorter, and it could match ordinary text.
const minSecretPart = 8

// minKeyLength is the shortest value redacted as a key. A Platform API key is
// "<prefix>.<secret>", far longer; a shorter or dotless value isn't a key, and
// redacting it — CHAINSTACK_API_KEY=1, say — would rewrite ordinary output.
const minKeyLength = 16

// minCutPart is the shortest start of a secret part that's redacted when an
// ellipsis follows it: a long message cut short can end inside the key.
const minCutPart = 4

// secrets is what output must never show: the API key, and its secret part
// after the dot. Every write to stdout and stderr goes through redact, so the
// key is replaced whatever printed it — an error the server sent back, a dry
// run's request body, a warning — as a backstop to never repeating input.
type secrets struct {
	mu     sync.Mutex
	values []string // longest first, so the whole key goes before its part
	parts  []string // the parts after the dot
}

// add makes key one of the secrets, with its part after the dot, if it's
// shaped like an API key. A nil secrets ignores it.
func (s *secrets) add(key string) {
	key = strings.TrimSpace(key)
	_, part, ok := strings.Cut(key, ".")
	if s == nil || !ok || len(key) < minKeyLength || len(part) < minSecretPart {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range []string{key, part} {
		if !slices.Contains(s.values, v) {
			s.values = append(s.values, v)
		}
	}
	if !slices.Contains(s.parts, part) {
		s.parts = append(s.parts, part)
	}
	slices.SortFunc(s.values, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
}

// redact replaces each secret in p, and the start of a secret part cut short
// by an ellipsis, as a long message truncated for display is. The key's public
// prefix, which output shows as "prefix…", is left alone.
func (s *secrets) redact(p []byte) []byte {
	if s == nil {
		return p
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range s.values {
		p = bytes.ReplaceAll(p, []byte(v), []byte(redacted))
	}
	if !bytes.Contains(p, []byte("…")) {
		return p
	}
	for _, part := range s.parts {
		for n := len(part) - 1; n >= minCutPart; n-- {
			p = bytes.ReplaceAll(p, []byte(part[:n]+"…"), []byte(redacted))
		}
	}
	return p
}

// redactingWriter writes through secrets. Each print reaches it as one write,
// so a key isn't split across two.
type redactingWriter struct {
	w io.Writer
	s *secrets
}

func (r redactingWriter) Write(p []byte) (int, error) {
	if _, err := r.w.Write(r.s.redact(p)); err != nil {
		return 0, err
	}
	return len(p), nil
}
