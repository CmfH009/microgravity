package router

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

type ensureMagnitudeOptions struct {
	BaseURL      string
	WaitTimeout  time.Duration
	PollInterval time.Duration
	FindBinary   func() (string, bool)
	StartProcess func(bin string) error
}

var ensureMagnitudeMu sync.Mutex

// MagnitudeStatus reports the live reachability, model count, and local binary
// availability of the bundled Magnitude inference server.
type MagnitudeStatus struct {
	BaseURL     string
	Reachable   bool
	ModelCount  int
	BinaryPath  string
	BinaryFound bool
}

func resolveMagnitudeBaseURL(baseURL string) string {
	target := strings.TrimSpace(baseURL)
	if target == "" {
		target = strings.TrimSpace(os.Getenv("MG_MAGNITUDE_URL"))
	}
	if target == "" {
		target = DefaultMagnitudeURL
	}
	return strings.TrimRight(target, "/")
}

// InspectMagnitude probes the local Magnitude inference server and checks
// whether the local Magnitude binary is installed.
func InspectMagnitude(ctx context.Context, baseURL string) MagnitudeStatus {
	return inspectMagnitudeWithOptions(ctx, ensureMagnitudeOptions{
		BaseURL:    resolveMagnitudeBaseURL(baseURL),
		FindBinary: findMagnitudeBinary,
	})
}

func inspectMagnitudeWithOptions(ctx context.Context, opts ensureMagnitudeOptions) MagnitudeStatus {
	if ctx == nil {
		ctx = context.Background()
	}
	baseURL := resolveMagnitudeBaseURL(opts.BaseURL)
	probeClient := &http.Client{Timeout: 1500 * time.Millisecond}
	reachable, count := probeMagnitudeHealth(ctx, probeClient, baseURL)

	findBin := opts.FindBinary
	if findBin == nil {
		findBin = findMagnitudeBinary
	}
	binPath, binFound := findBin()

	return MagnitudeStatus{
		BaseURL:     baseURL,
		Reachable:   reachable,
		ModelCount:  count,
		BinaryPath:  binPath,
		BinaryFound: binFound,
	}
}

// EnsureMagnitude checks whether the local Magnitude inference server is reachable
// and serving models. If it is not running and a local Magnitude CLI binary is installed,
// it launches `magnitude serve` detached in the background and waits briefly for the
// model catalog to become ready. Safe to call from any mg entrypoint (silent on stdout).
func EnsureMagnitude(ctx context.Context, baseURL string) bool {
	if testing.Testing() && strings.TrimSpace(os.Getenv("MG_MAGNITUDE_BIN")) == "" {
		return false
	}
	target := resolveMagnitudeBaseURL(baseURL)

	// Only auto-start when targeting the default local Magnitude endpoint (unless explicitly overridden via MG_MAGNITUDE_BIN).
	if !strings.EqualFold(target, DefaultMagnitudeURL) && strings.TrimSpace(os.Getenv("MG_MAGNITUDE_BIN")) == "" {
		return false
	}

	ensureMagnitudeMu.Lock()
	defer ensureMagnitudeMu.Unlock()

	return ensureMagnitudeWithOptions(ctx, ensureMagnitudeOptions{
		BaseURL:      target,
		WaitTimeout:  30 * time.Second,
		PollInterval: 300 * time.Millisecond,
		FindBinary:   findMagnitudeBinary,
		StartProcess: startMagnitudeDetached,
	})
}

func ensureMagnitudeWithOptions(ctx context.Context, opts ensureMagnitudeOptions) bool {
	if isEnvTruthy(os.Getenv("MG_NO_AUTOSTART_MAGNITUDE")) {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	baseURL := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if baseURL == "" {
		baseURL = DefaultMagnitudeURL
	}
	if !isLoopbackURL(baseURL) {
		return false
	}

	probeClient := &http.Client{Timeout: 1500 * time.Millisecond}
	// Fast path: already running and serving models.
	ok, count := probeMagnitudeHealth(ctx, probeClient, baseURL)
	if ok && count > 0 {
		return true
	}

	findBin := opts.FindBinary
	if findBin == nil {
		findBin = findMagnitudeBinary
	}
	bin, found := findBin()
	if !found || strings.TrimSpace(bin) == "" {
		return false
	}

	// Only spawn if the endpoint is not even answering HTTP 200 yet.
	if !ok {
		startFn := opts.StartProcess
		if startFn == nil {
			startFn = startMagnitudeDetached
		}
		if err := startFn(bin); err != nil {
			return false
		}
	}

	waitTimeout := opts.WaitTimeout
	if waitTimeout <= 0 {
		waitTimeout = 8 * time.Second
	}
	pollInterval := opts.PollInterval
	if pollInterval <= 0 {
		pollInterval = 300 * time.Millisecond
	}

	deadlineCtx, cancel := context.WithTimeout(ctx, waitTimeout)
	defer cancel()

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		if ok, count := probeMagnitudeHealth(deadlineCtx, probeClient, baseURL); ok && count > 0 {
			return true
		}
		select {
		case <-deadlineCtx.Done():
			// Even if models are still warming up, return true if server is at least answering HTTP 200.
			ok, _ := probeMagnitudeHealth(context.Background(), probeClient, baseURL)
			return ok
		case <-ticker.C:
		}
	}
}

func probeMagnitudeHealth(ctx context.Context, client *http.Client, baseURL string) (bool, int) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/models", nil)
	if err != nil {
		return false, 0
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, 0
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, 0
	}
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return false, 0
	}
	return true, len(payload.Data)
}

func findMagnitudeBinary() (string, bool) {
	if override := strings.TrimSpace(os.Getenv("MG_MAGNITUDE_BIN")); override != "" {
		if st, err := os.Stat(override); err == nil && !st.IsDir() {
			return override, true
		}
	}
	if path, err := exec.LookPath("magnitude"); err == nil && path != "" {
		return path, true
	}
	if runtime.GOOS == "windows" {
		candidates := make([]string, 0, 3)
		if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
			candidates = append(candidates,
				filepath.Join(localAppData, "Programs", "Magnitude CLI", "magnitude.exe"),
				filepath.Join(localAppData, "Programs", "Magnitude", "magnitude.exe"),
			)
		}
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			candidates = append(candidates, filepath.Join(home, ".magnitude", "bin", "magnitude.exe"))
		}
		for _, c := range candidates {
			if st, err := os.Stat(c); err == nil && !st.IsDir() {
				return c, true
			}
		}
	}
	return "", false
}

func startMagnitudeDetached(bin string) error {
	cmd := exec.Command(bin, "serve")
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	detachMagnitudeProcess(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	// Release handle so the child process runs independently of mg's lifecycle.
	if cmd.Process != nil {
		_ = cmd.Process.Release()
	}
	return nil
}

func isLoopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func isEnvTruthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
