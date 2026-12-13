package router

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestEnsureMagnitude_AlreadyRunningDoesNotSpawn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/inference/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"hf:LiquidAI/LFM3-1.7B-GGUF/LFM3-1.7B-QAD-Q4_0.gguf","name":"Liquid LFM3 1.7B"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	var spawned atomic.Int32
	opts := ensureMagnitudeOptions{
		BaseURL:      srv.URL + "/inference/v1",
		WaitTimeout:  500 * time.Millisecond,
		PollInterval: 20 * time.Millisecond,
		FindBinary:   func() (string, bool) { return "magnitude.exe", true },
		StartProcess: func(bin string) error {
			spawned.Add(1)
			return nil
		},
	}

	ready := ensureMagnitudeWithOptions(context.Background(), opts)
	if !ready {
		t.Fatalf("expected ready=true when Magnitude is already serving models")
	}
	if spawned.Load() != 0 {
		t.Fatalf("expected 0 spawns when Magnitude already running, got %d", spawned.Load())
	}
}

func TestEnsureMagnitude_SpawnsAndWaitsForModels(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/inference/v1/models" {
			http.NotFound(w, r)
			return
		}
		n := hits.Add(1)
		if n == 1 {
			// Initial probe before spawn: simulate server down / 503
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if n == 2 {
			// Warming up: server up, models not assessed yet
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"hf:ISTA-DASLab/Qwen4-35B-A3B-GSQ-RCO-GGUF/Qwen4-35B-A3B-GSQ-RCO-IQ2_S-00001-of-00002.gguf","name":"Qwen4 35B-A3B"}]}`))
	}))
	defer srv.Close()

	var spawned atomic.Int32
	opts := ensureMagnitudeOptions{
		BaseURL:      srv.URL + "/inference/v1",
		WaitTimeout:  2 * time.Second,
		PollInterval: 25 * time.Millisecond,
		FindBinary:   func() (string, bool) { return "magnitude.exe", true },
		StartProcess: func(bin string) error {
			spawned.Add(1)
			return nil
		},
	}

	ready := ensureMagnitudeWithOptions(context.Background(), opts)
	if !ready {
		t.Fatalf("expected ready=true after Magnitude spawns and publishes models")
	}
	if spawned.Load() != 1 {
		t.Fatalf("expected exactly 1 spawn, got %d", spawned.Load())
	}
	if hits.Load() < 3 {
		t.Fatalf("expected polling until non-empty model list, got %d hits", hits.Load())
	}
}

func TestEnsureMagnitude_DisabledByEnvSkipsSpawn(t *testing.T) {
	t.Setenv("MG_NO_AUTOSTART_MAGNITUDE", "1")
	var spawned atomic.Int32
	opts := ensureMagnitudeOptions{
		BaseURL:      "http://127.0.0.1:1/inference/v1",
		WaitTimeout:  200 * time.Millisecond,
		PollInterval: 20 * time.Millisecond,
		FindBinary:   func() (string, bool) { return "magnitude.exe", true },
		StartProcess: func(bin string) error {
			spawned.Add(1)
			return nil
		},
	}

	if ensureMagnitudeWithOptions(context.Background(), opts) {
		t.Fatalf("expected ready=false when MG_NO_AUTOSTART_MAGNITUDE=1")
	}
	if spawned.Load() != 0 {
		t.Fatalf("expected 0 spawns when disabled by env, got %d", spawned.Load())
	}
}

func TestEnsureMagnitude_SkipsNonLoopbackURL(t *testing.T) {
	var spawned atomic.Int32
	opts := ensureMagnitudeOptions{
		BaseURL:      "http://10.0.0.42:10100/inference/v1",
		WaitTimeout:  200 * time.Millisecond,
		PollInterval: 20 * time.Millisecond,
		FindBinary:   func() (string, bool) { return "magnitude.exe", true },
		StartProcess: func(bin string) error {
			spawned.Add(1)
			return nil
		},
	}

	if ensureMagnitudeWithOptions(context.Background(), opts) {
		t.Fatalf("expected ready=false for remote non-loopback Magnitude URL")
	}
	if spawned.Load() != 0 {
		t.Fatalf("expected 0 spawns for remote URL, got %d", spawned.Load())
	}
}

func TestEnsureMagnitude_MissingBinaryReturnsFalseQuietly(t *testing.T) {
	var spawned atomic.Int32
	opts := ensureMagnitudeOptions{
		BaseURL:      "http://127.0.0.1:1/inference/v1",
		WaitTimeout:  200 * time.Millisecond,
		PollInterval: 20 * time.Millisecond,
		FindBinary:   func() (string, bool) { return "", false },
		StartProcess: func(bin string) error {
			spawned.Add(1)
			return nil
		},
	}

	if ensureMagnitudeWithOptions(context.Background(), opts) {
		t.Fatalf("expected ready=false when magnitude binary is not installed")
	}
	if spawned.Load() != 0 {
		t.Fatalf("expected 0 spawns when binary missing, got %d", spawned.Load())
	}
}

func TestInspectMagnitude(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/inference/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"hf:model-a"},{"id":"hf:model-b"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	online := inspectMagnitudeWithOptions(context.Background(), ensureMagnitudeOptions{
		BaseURL:    srv.URL + "/inference/v1",
		FindBinary: func() (string, bool) { return "/fake/magnitude", true },
	})
	if !online.Reachable || online.ModelCount != 2 || !online.BinaryFound || online.BinaryPath != "/fake/magnitude" {
		t.Fatalf("unexpected online status: %+v", online)
	}

	downSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer downSrv.Close()

	offline := inspectMagnitudeWithOptions(context.Background(), ensureMagnitudeOptions{
		BaseURL:    downSrv.URL + "/inference/v1",
		FindBinary: func() (string, bool) { return "", false },
	})
	if offline.Reachable || offline.ModelCount != 0 || offline.BinaryFound {
		t.Fatalf("unexpected offline status: %+v", offline)
	}
}
