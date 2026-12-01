package main

import (
	"bytes"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSpinnerAnimatesAndClears(t *testing.T) {
	var out bytes.Buffer
	ticks := make(chan time.Time)
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		spin(&out, ticks, done, func() string { return "Working" })
	}()
	// Unbuffered ticks drive the animation without sleeps or timing races.
	ticks <- time.Time{}
	ticks <- time.Time{}
	close(done)
	<-stopped
	if got, want := out.String(), "\r\x1b[2K⠋ Working…\r\x1b[2K⠙ Working…\r\x1b[2K"; got != want {
		t.Fatalf("spinner = %q, want %q", got, want)
	}
}

func TestSpinnerShowsCurrentStep(t *testing.T) {
	var out bytes.Buffer
	var mu sync.Mutex
	label := "Thinking"
	// The goroutine only reads label after receiving a tick, which happens
	// after the test sets it, so the mutex also keeps the race detector calm.
	current := func() string {
		mu.Lock()
		defer mu.Unlock()
		return label
	}
	ticks := make(chan time.Time)
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		spin(&out, ticks, done, current)
	}()
	ticks <- time.Time{}
	mu.Lock()
	label = "Reading"
	mu.Unlock()
	ticks <- time.Time{}
	close(done)
	<-stopped
	// The shorter second label must not leave residue from the first.
	if got, want := out.String(), "\r\x1b[2K⠋ Thinking…\r\x1b[2K⠙ Reading…\r\x1b[2K"; got != want {
		t.Fatalf("spinner = %q, want %q", got, want)
	}
}

func TestSpinnerFastRunIsSilent(t *testing.T) {
	var out bytes.Buffer
	done := make(chan struct{})
	close(done)
	spin(&out, make(chan time.Time), done, func() string { return "Working" })
	if out.Len() != 0 {
		t.Fatalf("fast run printed %q", out.String())
	}
}

func TestSpinnerStopIsIdempotent(t *testing.T) {
	var out bytes.Buffer
	sp := startSpinner(&out, true)
	sp.stop()
	before := out.String()
	sp.stop()
	if out.String() != before {
		t.Fatal("spinner wrote after stop returned")
	}
}

func TestSpinnerStepAfterStopIsInert(t *testing.T) {
	var out bytes.Buffer
	sp := startSpinner(&out, true)
	sp.stop()
	// stop waits for the goroutine to exit, so a late step has no writer left.
	sp.step("Reading")
	if out.Len() != 0 {
		t.Fatalf("late step printed %q", out.String())
	}
}

func TestSpinnerDisabledIsSilent(t *testing.T) {
	var out bytes.Buffer
	sp := startSpinner(&out, false)
	sp.step("Thinking")
	sp.stop()
	sp.stop()
	if out.Len() != 0 {
		t.Fatalf("disabled spinner printed %q", out.String())
	}
}

func TestSpinnerDisabledForRedirectedStderr(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	old := os.Stderr
	os.Stderr = f
	t.Cleanup(func() { os.Stderr = old })
	if spinnerEnabled() {
		t.Fatal("spinner enabled for a regular file")
	}
	// /dev/null is a character device, but not a terminal.
	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = devNull.Close() }()
	os.Stderr = devNull
	if spinnerEnabled() {
		t.Fatal("spinner enabled for /dev/null")
	}
}

func TestSpinnerFramesDoNotIncludeNewlines(t *testing.T) {
	var out bytes.Buffer
	ticks := make(chan time.Time)
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		spin(&out, ticks, done, func() string { return "Working" })
	}()
	for i := 0; i < 12; i++ {
		ticks <- time.Time{}
	}
	close(done)
	<-stopped
	if strings.Contains(out.String(), "\n") || strings.Count(out.String(), "Working…") != 12 {
		t.Fatalf("unexpected animation output: %q", out.String())
	}
}
