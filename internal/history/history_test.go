package history

import (
	"testing"
)

func TestSaveAndLoadVisionHistory(t *testing.T) {
	tempDir := t.TempDir()
	h := NewHistoryWithDir(tempDir)

	entry := HistoryEntry{
		UserText: "Inspect diagram",
		Images:   []string{"data:image/png;base64,iVBORw0KGgo..."},
	}

	err := h.SaveEntry(entry)
	if err != nil {
		t.Fatalf("SaveEntry failed: %v", err)
	}

	loaded, err := h.LoadEntries()
	if err != nil || len(loaded) != 1 {
		t.Fatalf("Expected 1 loaded entry, got %d", len(loaded))
	}
	if len(loaded[0].Images) != 1 {
		t.Errorf("Expected 1 image payload in loaded history")
	}
}

func TestSessionScopedHistoryIsolation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)

	if err := SaveHistoryFor("alpha", "User: alpha\n"); err != nil {
		t.Fatalf("SaveHistoryFor alpha failed: %v", err)
	}
	if err := SaveHistoryFor("beta", "User: beta\n"); err != nil {
		t.Fatalf("SaveHistoryFor beta failed: %v", err)
	}

	gotA, err := LoadHistoryFor("alpha")
	if err != nil || gotA != "User: alpha\n" {
		t.Fatalf("unexpected alpha history: %q, %v", gotA, err)
	}
	gotB, err := LoadHistoryFor("beta")
	if err != nil || gotB != "User: beta\n" {
		t.Fatalf("unexpected beta history: %q, %v", gotB, err)
	}

	if err := ClearHistoryFor("alpha"); err != nil {
		t.Fatalf("ClearHistoryFor alpha failed: %v", err)
	}
	gotA, err = LoadHistoryFor("alpha")
	if err != nil || gotA != "" {
		t.Fatalf("expected empty alpha history after clear, got %q, %v", gotA, err)
	}
	gotB, err = LoadHistoryFor("beta")
	if err != nil || gotB != "User: beta\n" {
		t.Fatalf("expected beta history intact, got %q, %v", gotB, err)
	}
}
