package chainstack

import (
	"fmt"
	"io"
	"sync"
)

// console writes stderr notices with a marker, colored when stderr is a
// terminal.
type console struct {
	mu    sync.Mutex
	out   io.Writer
	color bool
}

const (
	colorReset  = "\033[0m"
	colorRed    = "\033[31m"
	colorGreen  = "\033[32m"
	colorYellow = "\033[33m"
	colorCyan   = "\033[36m"
)

func (c *console) Success(format string, args ...any) { c.line(colorGreen, "✓", format, args...) }

func (c *console) Error(format string, args ...any) { c.line(colorRed, "✗", format, args...) }

func (c *console) Warning(format string, args ...any) { c.line(colorYellow, "!", format, args...) }

func (c *console) Info(format string, args ...any) { c.line(colorCyan, "→", format, args...) }

func (c *console) line(color, marker, format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.color {
		marker = color + marker + colorReset
	}
	fprintf(c.out, "%s %s\n", marker, fmt.Sprintf(format, args...))
}

// fprintf writes to w. Stderr messages that can't be written are dropped:
// there's nowhere left to report them. Results go through Printer.Resource and
// List, which return their write errors.
func fprintf(w io.Writer, format string, args ...any) {
	if _, err := fmt.Fprintf(w, format, args...); err != nil {
		return
	}
}
