package main

import (
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// spinner keeps progress on stderr, leaving stdout for the answer. step
// relabels the indicator with the current activity (Thinking, Reading, ...),
// and the loop calls it as it advances. Fast runs finish before the first
// tick, so they never flash a transient indicator.
type spinner struct {
	w       io.Writer
	mu      sync.Mutex
	label   string
	ticks   *time.Ticker
	done    chan struct{}
	stopped chan struct{}
	once    sync.Once
}

// startSpinner returns a spinning spinner, or an inert one when w is not an
// interactive terminal. An inert spinner's step is a no-op and its stop
// returns immediately.
func startSpinner(w io.Writer, enabled bool) *spinner {
	s := &spinner{w: w, label: "Working"}
	if !enabled {
		return s
	}
	s.ticks = time.NewTicker(100 * time.Millisecond)
	s.done, s.stopped = make(chan struct{}), make(chan struct{})
	go func() {
		defer close(s.stopped)
		defer s.ticks.Stop()
		spin(s.w, s.ticks.C, s.done, s.current)
	}()
	return s
}

// step relabels the indicator; the new label appears on the next tick.
func (s *spinner) step(label string) {
	s.mu.Lock()
	s.label = label
	s.mu.Unlock()
}

// stop erases the indicator and waits for cleanup. Safe to call more than
// once; on an inert spinner it returns immediately.
func (s *spinner) stop() {
	if s.done == nil {
		return
	}
	s.once.Do(func() { close(s.done) })
	<-s.stopped
}

func (s *spinner) current() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.label
}

func spinnerEnabled() bool {
	_, err := unix.IoctlGetWinsize(int(os.Stderr.Fd()), unix.TIOCGWINSZ)
	return err == nil && os.Getenv("TERM") != "dumb"
}

// spin animates one indicator line, redrawing it with label() on every tick.
// Each frame clears the whole line first so a shorter label leaves no residue.
func spin(w io.Writer, ticks <-chan time.Time, done <-chan struct{}, label func() string) {
	frames := []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
	frame := 0
	for {
		select {
		case <-done:
			if frame > 0 {
				_, _ = fmt.Fprint(w, "\r\x1b[2K")
			}
			return
		case <-ticks:
			_, _ = fmt.Fprintf(w, "\r\x1b[2K%c %s…", frames[frame%len(frames)], label())
			frame++
		}
	}
}
