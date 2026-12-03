package cli

import (
	"bytes"
	"cmp"
	"io"
	"slices"
	"strings"
	"sync"
)

// redacted replaces a secret in output.
const redacted = "<redacted>"

// minSecretPart is the shortest part of a key after its dot that's redacted on
// its own: shorter, and it could match ordinary text.
const minSecretPart = 8

// secrets is what output must never show: the API key, and its secret part
// after the dot. Every write to stdout and stderr goes through redact, so the
// key is replaced whatever printed it — an error the server sent back, a dry
// run's request body, a warning — as a backstop to never repeating input.
type secrets struct {
	mu     sync.Mutex
	values []string // longest first, so the whole key goes before its part
}

// add makes key one of the secrets, with its part after the dot.
func (s *secrets) add(key string) {
	key = strings.TrimSpace(key)
	if key == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	values := []string{key}
	if _, part, ok := strings.Cut(key, "."); ok && len(part) >= minSecretPart {
		values = append(values, part)
	}
	for _, v := range values {
		if !slices.Contains(s.values, v) {
			s.values = append(s.values, v)
		}
	}
	slices.SortFunc(s.values, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
}

func (s *secrets) redact(p []byte) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range s.values {
		p = bytes.ReplaceAll(p, []byte(v), []byte(redacted))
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
