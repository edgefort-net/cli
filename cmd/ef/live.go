package main

import (
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

// live is the line that shows ef is working while it waits; only on a terminal. A nil live shows nothing.
type live struct {
	mu    sync.Mutex
	w     io.Writer
	texts []func() string // what is going on; the last one shows
	since time.Time
	shown bool
	n     int
}

// showAfter keeps the line away from what is done at once.
const showAfter = 300 * time.Millisecond

// newLive is for a terminal that can clear a line.
func newLive(f *os.File) *live {
	if os.Getenv("TERM") == "dumb" || !terminal(f) || !clears(f) {
		return nil
	}
	return &live{w: f}
}

// Write puts a line of text where the live line was.
func (l *live) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.clear()
	return l.w.Write(p)
}

func (l *live) clear() {
	if l.shown {
		fmt.Fprint(l.w, "\r\x1b[K")
		l.shown = false
	}
}

func (l *live) draw() {
	if len(l.texts) == 0 || time.Since(l.since) < showAfter {
		return
	}
	l.n++
	fmt.Fprintf(l.w, "\r%c %s\x1b[K", []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")[l.n%10], clean(l.texts[len(l.texts)-1]()))
	l.shown = true
}

// wait shows the text until the returned function is called. A wait inside another one does not replace its text
// unless it knows more (over).
func (l *live) wait(text func() string, over bool) func() {
	if l == nil {
		return func() {}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.texts) > 0 && !over {
		return func() {}
	}
	l.texts = append(l.texts, text)
	if len(l.texts) == 1 {
		l.since = time.Now()
	}
	done, once := make(chan struct{}), sync.Once{}
	go func() {
		t := time.NewTicker(100 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				l.mu.Lock()
				select {
				case <-done:
				default:
					l.draw()
				}
				l.mu.Unlock()
			}
		}
	}()
	return func() {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			close(done)
			l.texts = l.texts[:len(l.texts)-1]
			l.clear()
		})
	}
}

// during shows a fixed text.
func (l *live) during(text string) func() { return l.wait(func() string { return text }, true) }
