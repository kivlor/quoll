package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSpinnerAnimatesAndClears(t *testing.T) {
	var out bytes.Buffer
	ticks := make(chan time.Time)
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		spin(&out, ticks, done)
	}()
	// Unbuffered ticks drive the animation without sleeps or timing races.
	ticks <- time.Time{}
	ticks <- time.Time{}
	close(done)
	<-stopped
	if got, want := out.String(), "\r⠋ Working…\r⠙ Working…\r\x1b[2K"; got != want {
		t.Fatalf("spinner = %q, want %q", got, want)
	}
}

func TestSpinnerFastRunIsSilent(t *testing.T) {
	var out bytes.Buffer
	done := make(chan struct{})
	close(done)
	spin(&out, make(chan time.Time), done)
	if out.Len() != 0 {
		t.Fatalf("fast run printed %q", out.String())
	}
}

func TestSpinnerStopIsIdempotent(t *testing.T) {
	var out bytes.Buffer
	stop := startSpinner(&out, true)
	stop()
	before := out.String()
	stop()
	if out.String() != before {
		t.Fatal("spinner wrote after stop returned")
	}
}

func TestSpinnerDisabledIsSilent(t *testing.T) {
	var out bytes.Buffer
	stop := startSpinner(&out, false)
	stop()
	stop()
	if out.Len() != 0 {
		t.Fatalf("disabled spinner printed %q", out.String())
	}
}

func TestSpinnerDisabledForRedirectedStderr(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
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
	defer devNull.Close()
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
		spin(&out, ticks, done)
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
