package tui

import (
	"strings"
	"sync"

	tea "github.com/charmbracelet/bubbletea"
)

// StreamWriter bridges streaming turn output into Bubble Tea messages via a Dispatcher.
// When no Dispatcher is attached (e.g. unit tests), chunks are safely buffered without error.
type StreamWriter struct {
	mu         sync.Mutex
	dispatcher *Dispatcher
	gen        uint64
	makeMsg    func(gen uint64, chunk string) tea.Msg
	buf        strings.Builder
}

// NewStreamWriter creates a StreamWriter bound to a Dispatcher and turn generation.
func NewStreamWriter(disp *Dispatcher, gen uint64, makeMsg func(gen uint64, chunk string) tea.Msg) *StreamWriter {
	return &StreamWriter{
		dispatcher: disp,
		gen:        gen,
		makeMsg:    makeMsg,
	}
}

// Write buffers p and asynchronously dispatches a chunk message if a Dispatcher is configured.
func (w *StreamWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	chunk := string(p)
	w.mu.Lock()
	w.buf.WriteString(chunk)
	disp := w.dispatcher
	gen := w.gen
	makeMsg := w.makeMsg
	w.mu.Unlock()

	if disp != nil && makeMsg != nil {
		disp.Send(makeMsg(gen, chunk))
	}
	return len(p), nil
}

// String returns the accumulated streamed text.
func (w *StreamWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}
