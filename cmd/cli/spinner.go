package main

import (
	"fmt"
	"os"
	"sync"
	"time"
)

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// cliSpinner renders an animated TTY progress spinner on stderr in pretty mode.
// All methods are safe no-ops when stderr is not a TTY, --quiet is set, or
// --output is not "pretty".
type cliSpinner struct {
	enabled bool
	mu      sync.Mutex
	label   string
	started time.Time
	stopCh  chan struct{}
	doneCh  chan struct{}
	stopped bool
}

// newSpinner starts a spinner with label when stderr is an interactive TTY in pretty mode.
func newSpinner(label string) *cliSpinner {
	s := &cliSpinner{
		enabled: isTTY(os.Stderr) && !opts.Quiet && opts.Output == "pretty",
		label:   label,
		started: time.Now(),
	}
	if !s.enabled {
		return s
	}
	s.stopCh = make(chan struct{})
	s.doneCh = make(chan struct{})
	go s.run()
	return s
}

func (s *cliSpinner) run() {
	defer close(s.doneCh)
	ticker := time.NewTicker(80 * time.Millisecond)
	defer ticker.Stop()

	frameIdx := 0
	s.render(frameIdx)
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			frameIdx = (frameIdx + 1) % len(spinnerFrames)
			s.render(frameIdx)
		}
	}
}

func (s *cliSpinner) render(frameIdx int) {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	label := s.label
	elapsed := time.Since(s.started)
	s.mu.Unlock()

	frame := spinnerFrames[frameIdx]
	if isStderrColorEnabled() {
		frame = ansiCyan + frame + ansiReset
	}

	suffix := ""
	if elapsed >= 300*time.Millisecond {
		if isStderrColorEnabled() {
			suffix = fmt.Sprintf(" %s(%s)%s", ansiDim, fmtElapsed(elapsed), ansiReset)
		} else {
			suffix = fmt.Sprintf(" (%s)", fmtElapsed(elapsed))
		}
	}
	fmt.Fprintf(os.Stderr, "\r%s %s%s\x1b[K", frame, label, suffix)
}

// Update replaces the spinner status text.
func (s *cliSpinner) Update(label string) {
	if !s.enabled {
		return
	}
	s.mu.Lock()
	s.label = label
	s.mu.Unlock()
}

// Stop halts the spinner and clears its terminal line. Safe to call multiple times.
func (s *cliSpinner) Stop() {
	if !s.enabled {
		return
	}
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	close(s.stopCh)
	s.mu.Unlock()

	<-s.doneCh
	clearTTYLine(os.Stderr)
}
