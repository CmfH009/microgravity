package tui

import (
	"strings"

	"github.com/CmfH009/microgravity/internal/router"
	"github.com/CmfH009/microgravity/internal/sessions"
	"github.com/CmfH009/microgravity/internal/slash"
)

// ApplyFilterListKey updates cursor/filter state for searchable picker overlays.
// Returns true when the key was handled by navigation or filter editing.
func ApplyFilterListKey(key string, runes []rune, filter *string, cursor *int, count int) bool {
	switch key {
	case "up", "ctrl+p":
		if *cursor > 0 {
			*cursor--
		}
		return true
	case "down", "ctrl+n":
		if *cursor < count-1 {
			*cursor++
		}
		return true
	case "backspace":
		r := []rune(*filter)
		if len(r) > 0 {
			*filter = string(r[:len(r)-1])
			*cursor = 0
		}
		return true
	case "ctrl+u":
		*filter = ""
		*cursor = 0
		return true
	default:
		if len(runes) > 0 {
			*filter += string(runes)
			*cursor = 0
			return true
		}
		return false
	}
}

// ModelPicker manages the local model picker overlay state.
type ModelPicker struct {
	Open   bool
	Filter string
	Cursor int
}

// OpenWithActive opens the model picker and pre-selects activeID if present.
func (p *ModelPicker) OpenWithActive(models []router.DiscoveredModel, activeID string) {
	p.Open = true
	p.Filter = ""
	p.Cursor = 0
	for i, dm := range models {
		if strings.EqualFold(dm.ID, activeID) {
			p.Cursor = i
			break
		}
	}
}

// Close closes the model picker and clears its filter.
func (p *ModelPicker) Close() {
	p.Open = false
	p.Filter = ""
}

// Filtered returns models matching the current case-insensitive filter.
func (p *ModelPicker) Filtered(all []router.DiscoveredModel) []router.DiscoveredModel {
	q := strings.ToLower(strings.TrimSpace(p.Filter))
	if q == "" {
		return all
	}
	out := make([]router.DiscoveredModel, 0, len(all))
	for _, dm := range all {
		hay := strings.ToLower(dm.ID + " " + dm.Name + " " + dm.Backend)
		if strings.Contains(hay, q) {
			out = append(out, dm)
		}
	}
	return out
}

// HandleKey updates navigation/filter state for the model picker.
func (p *ModelPicker) HandleKey(key string, runes []rune, count int) bool {
	return ApplyFilterListKey(key, runes, &p.Filter, &p.Cursor, count)
}

// SessionPicker manages the session switcher overlay state.
type SessionPicker struct {
	Open   bool
	List   []sessions.SessionInfo
	Filter string
	Cursor int
}

// OpenWithList opens the session picker with the given session list.
func (p *SessionPicker) OpenWithList(list []sessions.SessionInfo) {
	p.Open = true
	p.List = list
	p.Filter = ""
	p.Cursor = 0
}

// Close closes the session picker and clears its filter.
func (p *SessionPicker) Close() {
	p.Open = false
	p.Filter = ""
}

// Filtered returns sessions matching the current case-insensitive filter.
func (p *SessionPicker) Filtered() []sessions.SessionInfo {
	q := strings.ToLower(strings.TrimSpace(p.Filter))
	if q == "" {
		return p.List
	}
	out := make([]sessions.SessionInfo, 0, len(p.List))
	for _, s := range p.List {
		if strings.Contains(strings.ToLower(s.Name), q) {
			out = append(out, s)
		}
	}
	return out
}

// HandleKey updates navigation/filter state for the session picker.
func (p *SessionPicker) HandleKey(key string, runes []rune, count int) bool {
	return ApplyFilterListKey(key, runes, &p.Filter, &p.Cursor, count)
}

// RewindPicker manages the git checkpoint rewind overlay state.
type RewindPicker struct {
	Open        bool
	Checkpoints []slash.CheckpointItem
	Cursor      int
}

// OpenWithCheckpoints opens the rewind picker with the provided checkpoints.
func (p *RewindPicker) OpenWithCheckpoints(ckpts []slash.CheckpointItem) {
	p.Open = true
	p.Checkpoints = ckpts
	p.Cursor = 0
}

// Close closes the rewind picker.
func (p *RewindPicker) Close() {
	p.Open = false
}

// MoveUp moves the selection cursor up one item.
func (p *RewindPicker) MoveUp() {
	if p.Cursor > 0 {
		p.Cursor--
	}
}

// MoveDown moves the selection cursor down one item.
func (p *RewindPicker) MoveDown() {
	if p.Cursor < len(p.Checkpoints)-1 {
		p.Cursor++
	}
}

// Selected returns the currently highlighted checkpoint, if any.
func (p *RewindPicker) Selected() (slash.CheckpointItem, bool) {
	if p.Cursor < 0 || p.Cursor >= len(p.Checkpoints) {
		return slash.CheckpointItem{}, false
	}
	return p.Checkpoints[p.Cursor], true
}

// ApprovalModal manages scroll state for the tool approval confirmation modal.
type ApprovalModal struct {
	Scroll int
}

// ResetScroll resets the diff scroll offset to 0.
func (m *ApprovalModal) ResetScroll() {
	m.Scroll = 0
}

// ScrollUp scrolls the approval diff up by 1 line.
func (m *ApprovalModal) ScrollUp() {
	if m.Scroll > 0 {
		m.Scroll--
	}
}

// ScrollDown scrolls the approval diff down by 1 line.
func (m *ApprovalModal) ScrollDown() {
	m.Scroll++
}

// PageUp scrolls the approval diff up by 10 lines.
func (m *ApprovalModal) PageUp() {
	if m.Scroll > 10 {
		m.Scroll -= 10
	} else {
		m.Scroll = 0
	}
}

// PageDown scrolls the approval diff down by 10 lines.
func (m *ApprovalModal) PageDown() {
	m.Scroll += 10
}
