package chainstack

import (
	"fmt"
	"io"
	"strconv"
	"sync"
)

// statusLine is stderr with room for one line of progress, rewritten in place.
// Every other write to stderr erases the line first, so messages never run
// into it. It only shows on a terminal: Printer.Progress checks.
type statusLine struct {
	mu    sync.Mutex
	w     io.Writer
	shown bool
}

func (s *statusLine) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.eraseLocked()
	return s.w.Write(b)
}

func (s *statusLine) show(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fprintf(s.w, "\r\033[K%s", text)
	s.shown = true
}

func (s *statusLine) erase() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.eraseLocked()
}

func (s *statusLine) eraseLocked() {
	if s.shown {
		fprintf(s.w, "\r\033[K")
		s.shown = false
	}
}

// Progress shows how far a long read has got as one line on stderr, replaced
// by the next call and erased by any other output. It shows only when
// ProgressLine is set: stderr is a terminal that understands the erase.
func (p *Printer) Progress(format string, args ...any) {
	if p.ProgressLine && p.status != nil {
		p.status.show(terminalSafe(fmt.Sprintf(format, args...)))
	}
}

// ProgressDone erases the progress line, if one shows.
func (p *Printer) ProgressDone() {
	if p.status != nil {
		p.status.erase()
	}
}

// Thousands formats n with comma separators, as in 12,345.
func Thousands(n int) string {
	s := strconv.Itoa(n)
	sign := ""
	if n < 0 {
		sign, s = "-", s[1:]
	}
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return sign + s
}
