package tui

import (
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/CmfH009/microgravity/internal/router"
	"github.com/CmfH009/microgravity/internal/sessions"
	"github.com/CmfH009/microgravity/internal/slash"
)

type testChunkMsg struct {
	gen  uint64
	text string
}

func testCoalesce(prev, next tea.Msg) (tea.Msg, bool) {
	p, ok1 := prev.(testChunkMsg)
	n, ok2 := next.(testChunkMsg)
	if ok1 && ok2 && p.gen == n.gen {
		p.text += n.text
		return p, true
	}
	return nil, false
}

func TestDispatcher_FIFOAndCoalescing(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var got []tea.Msg
	done := make(chan struct{})

	d := NewDispatcher(testCoalesce)
	// Enqueue before attaching sender to test deterministic coalescing + FIFO.
	d.Send(testChunkMsg{gen: 1, text: "hello "})
	d.Send(testChunkMsg{gen: 1, text: "world"})
	d.Send(testChunkMsg{gen: 2, text: "next"})
	d.Send("sentinel")

	if qlen := d.QueueLen(); qlen != 3 {
		t.Fatalf("QueueLen = %d, want 3 after coalescing", qlen)
	}

	d.AttachSender(func(msg tea.Msg) {
		mu.Lock()
		got = append(got, msg)
		if s, ok := msg.(string); ok && s == "sentinel" {
			close(done)
		}
		mu.Unlock()
	})
	defer d.Stop()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for dispatched messages")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 3 {
		t.Fatalf("got %d messages, want 3: %#v", len(got), got)
	}
	if c, ok := got[0].(testChunkMsg); !ok || c.gen != 1 || c.text != "hello world" {
		t.Fatalf("got[0] = %#v, want coalesced gen=1 'hello world'", got[0])
	}
	if c, ok := got[1].(testChunkMsg); !ok || c.gen != 2 || c.text != "next" {
		t.Fatalf("got[1] = %#v, want gen=2 'next'", got[1])
	}
}

func TestDispatcher_NonBlockingOnBlockedSender(t *testing.T) {
	t.Parallel()

	block := make(chan struct{})
	d := NewDispatcherWithSender(func(msg tea.Msg) {
		<-block
	}, nil)
	defer func() {
		close(block)
		d.Stop()
	}()

	// TRAP-040: Send must return immediately even when downstream sender is blocked.
	start := time.Now()
	for i := 0; i < 10; i++ {
		d.Send(i)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("Send blocked for %v; must be non-blocking", elapsed)
	}
}

func TestStreamWriter_BuffersAndDispatches(t *testing.T) {
	t.Parallel()

	ch := make(chan tea.Msg, 4)
	d := NewDispatcherWithSender(func(msg tea.Msg) { ch <- msg }, nil)
	defer d.Stop()

	w := NewStreamWriter(d, 7, func(gen uint64, chunk string) tea.Msg {
		return testChunkMsg{gen: gen, text: chunk}
	})
	n, err := w.Write([]byte("abc"))
	if err != nil || n != 3 {
		t.Fatalf("Write returned (%d, %v)", n, err)
	}
	if w.String() != "abc" {
		t.Fatalf("String() = %q, want abc", w.String())
	}

	select {
	case msg := <-ch:
		c, ok := msg.(testChunkMsg)
		if !ok || c.gen != 7 || c.text != "abc" {
			t.Fatalf("dispatched %#v, want gen=7 text=abc", msg)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for StreamWriter dispatch")
	}
}

func TestOverlays_StateTransitions(t *testing.T) {
	t.Parallel()

	t.Run("ModelPicker", func(t *testing.T) {
		var mp ModelPicker
		models := []router.DiscoveredModel{
			{ID: "gemma4:e2b", Name: "Gemma 4 E2B", Backend: "ollama"},
			{ID: "hf:qwen4", Name: "Qwen4", Backend: "magnitude"},
		}
		mp.OpenWithActive(models, "hf:qwen4")
		if !mp.Open || mp.Cursor != 1 {
			t.Fatalf("expected Open=true Cursor=1, got %+v", mp)
		}
		mp.HandleKey("q", []rune{'q'}, len(models))
		filtered := mp.Filtered(models)
		if len(filtered) != 1 || filtered[0].ID != "hf:qwen4" {
			t.Fatalf("unexpected filtered models: %+v", filtered)
		}
		mp.Close()
		if mp.Open || mp.Filter != "" {
			t.Fatalf("expected closed & cleared, got %+v", mp)
		}
	})

	t.Run("SessionPicker", func(t *testing.T) {
		var sp SessionPicker
		sp.OpenWithList([]sessions.SessionInfo{{Name: "alpha"}, {Name: "beta"}})
		if !sp.Open || len(sp.Filtered()) != 2 {
			t.Fatalf("unexpected SessionPicker state: %+v", sp)
		}
		sp.HandleKey("down", nil, 2)
		if sp.Cursor != 1 {
			t.Fatalf("Cursor = %d, want 1", sp.Cursor)
		}
		sp.HandleKey("b", []rune{'b'}, 2)
		if got := sp.Filtered(); len(got) != 1 || got[0].Name != "beta" {
			t.Fatalf("unexpected filtered sessions: %+v", got)
		}
		sp.Close()
		if sp.Open {
			t.Fatal("expected SessionPicker closed")
		}
	})

	t.Run("RewindPicker", func(t *testing.T) {
		var rp RewindPicker
		rp.OpenWithCheckpoints([]slash.CheckpointItem{{CommitSHA: "aaa"}, {CommitSHA: "bbb"}})
		rp.MoveDown()
		sel, ok := rp.Selected()
		if !ok || sel.CommitSHA != "bbb" {
			t.Fatalf("Selected = (%+v, %v), want bbb", sel, ok)
		}
		rp.MoveUp()
		sel, _ = rp.Selected()
		if sel.CommitSHA != "aaa" {
			t.Fatalf("Selected after MoveUp = %+v, want aaa", sel)
		}
		rp.Close()
		if rp.Open {
			t.Fatal("expected RewindPicker closed")
		}
	})

	t.Run("ApprovalModal", func(t *testing.T) {
		var am ApprovalModal
		am.ScrollDown()
		am.PageDown()
		if am.Scroll != 11 {
			t.Fatalf("Scroll = %d, want 11", am.Scroll)
		}
		am.PageUp()
		if am.Scroll != 1 {
			t.Fatalf("Scroll = %d, want 1", am.Scroll)
		}
		am.ResetScroll()
		if am.Scroll != 0 {
			t.Fatalf("Scroll = %d, want 0", am.Scroll)
		}
	})
}
