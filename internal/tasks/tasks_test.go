package tasks

import (
	"context"
	"encoding/json"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/CmfH009/microgravity/internal/events"
)

func TestTaskManagerSynchronousExecution(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "task_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	eb := events.NewEventBus()
	notifyChan := make(chan string, 10)
	mgr := NewManager(tempDir, eb, notifyChan)

	ctx := context.Background()
	res, err := mgr.Launch(ctx, "echo 'hello tasks'", tempDir, 5000, "test-conv")
	if err != nil {
		t.Fatalf("Launch failed: %v", err)
	}

	if res.IsBackground {
		t.Errorf("Expected synchronous execution, got background")
	}
	if res.ExitCode != 0 {
		t.Errorf("Expected exit code 0, got %d", res.ExitCode)
	}
	if !strings.Contains(res.Output, "hello tasks") {
		t.Errorf("Expected output containing 'hello tasks', got %q", res.Output)
	}

	tasks := mgr.List()
	if len(tasks) != 1 {
		t.Errorf("Expected 1 task, got %d", len(tasks))
	}
}

func TestTaskManagerBackgroundAndKill(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "task_test_bg_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	eb := events.NewEventBus()
	notifyChan := make(chan string, 10)
	mgr := NewManager(tempDir, eb, notifyChan)

	ctx := context.Background()
	// Launch command that sleeps
	sleepCmd := "sleep 5"
	if runtime.GOOS == "windows" {
		sleepCmd = "Start-Sleep -Seconds 5"
	}
	res, err := mgr.Launch(ctx, sleepCmd, tempDir, 200, "test-conv")
	if err != nil {
		t.Fatalf("Launch failed: %v", err)
	}

	if !res.IsBackground {
		t.Fatalf("Expected background task, got synchronous")
	}

	// Check status
	status, err := mgr.GetStatusOutput(res.TaskID)
	if err != nil {
		t.Fatalf("GetStatusOutput failed: %v", err)
	}
	if !strings.Contains(status, "RUNNING") {
		t.Errorf("Expected status to contain RUNNING, got: %s", status)
	}

	// Kill task
	killed := mgr.Kill(res.TaskID)
	if !killed {
		t.Errorf("Expected task to be killed")
	}

	time.Sleep(100 * time.Millisecond)
	task, ok := mgr.Get(res.TaskID)
	if !ok {
		t.Fatal("expected task to remain queryable")
	}
	task.mu.RLock()
	status = string(task.Status)
	task.mu.RUnlock()
	if status != string(StatusKilled) {
		t.Errorf("Expected task status KILLED, got %s", status)
	}
}

func TestTaskManagerLongOutputLineNoDeadlock(t *testing.T) {
	tempDir := t.TempDir()
	mgr := NewManager(tempDir, nil, nil)

	// Emit a single >128KB line without newlines (previously deadlocked 64KB bufio.Scanner).
	cmdLine := "python -c \"print('x' * 131072, end='')\""
	if runtime.GOOS == "windows" {
		cmdLine = "[Console]::Write('x' * 131072)"
	}
	res, err := mgr.Launch(context.Background(), cmdLine, tempDir, 10000, "long-line")
	if err != nil {
		t.Fatalf("Launch failed: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("Expected exit code 0, got %d (output: %q)", res.ExitCode, res.Output)
	}
	if len(res.Output) < 131072 {
		t.Errorf("Expected at least 131072 bytes of output, got %d", len(res.Output))
	}
}

func TestTaskManagerListSnapshotMarshalRace(t *testing.T) {
	tempDir := t.TempDir()
	mgr := NewManager(tempDir, nil, nil)

	sleepCmd := "sleep 2"
	if runtime.GOOS == "windows" {
		sleepCmd = "Start-Sleep -Seconds 2"
	}
	res, err := mgr.Launch(context.Background(), sleepCmd, tempDir, 50, "snap-conv")
	if err != nil {
		t.Fatalf("Launch failed: %v", err)
	}
	defer mgr.Kill(res.TaskID)

	snapshots := mgr.List()
	if len(snapshots) != 1 {
		t.Fatalf("Expected 1 snapshot, got %d", len(snapshots))
	}
	if _, err := json.MarshalIndent(snapshots, "", "  "); err != nil {
		t.Fatalf("json.MarshalIndent failed: %v", err)
	}
}
