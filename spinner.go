package main

import (
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// startSpinner keeps progress on stderr, leaving stdout for the answer. Fast
// runs finish before the first tick, so they don't flash a transient indicator.
// The returned stop waits for cleanup and is safe to call more than once.
func startSpinner(w io.Writer, enabled bool) func() {
	if !enabled {
		return func() {}
	}
	ticks := time.NewTicker(100 * time.Millisecond)
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		defer ticks.Stop()
		spin(w, ticks.C, done)
	}()
	var once sync.Once
	return func() {
		once.Do(func() { close(done) })
		<-stopped
	}
}

func spinnerEnabled() bool {
	_, err := unix.IoctlGetWinsize(int(os.Stderr.Fd()), unix.TIOCGWINSZ)
	return err == nil && os.Getenv("TERM") != "dumb"
}

func spin(w io.Writer, ticks <-chan time.Time, done <-chan struct{}) {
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
			_, _ = fmt.Fprintf(w, "\r%c Working…", frames[frame%len(frames)])
			frame++
		}
	}
}
