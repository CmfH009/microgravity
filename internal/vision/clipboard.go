package vision

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// ErrNoClipboardImage is returned when the system clipboard does not contain an image.
var ErrNoClipboardImage = errors.New("no image found in system clipboard")

type cmdRunner func(ctx context.Context, name string, args ...string) ([]byte, error)
type lookPathFn func(file string) (string, error)

// ClipboardReader extracts clipboard images to temporary PNG files.
type ClipboardReader struct {
	goos     string
	run      cmdRunner
	lookPath lookPathFn
	now      func() time.Time
}

// NewClipboardReader returns a ClipboardReader configured for the current OS.
func NewClipboardReader() *ClipboardReader {
	return &ClipboardReader{
		goos: runtime.GOOS,
		run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			cmd := exec.CommandContext(ctx, name, args...)
			var out bytes.Buffer
			cmd.Stdout = &out
			cmd.Stderr = &out
			err := cmd.Run()
			return out.Bytes(), err
		},
		lookPath: exec.LookPath,
		now:      time.Now,
	}
}

// ReadClipboardImage extracts an image from the system clipboard into outDir
// (or os.TempDir() if empty) and returns the saved PNG file path.
func ReadClipboardImage(ctx context.Context, outDir string) (string, error) {
	return NewClipboardReader().ReadImage(ctx, outDir)
}

// ReadImage extracts an image from the system clipboard into outDir (or
// os.TempDir() if empty) and returns the saved PNG file path.
func (r *ClipboardReader) ReadImage(ctx context.Context, outDir string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(outDir) == "" {
		outDir = filepath.Join(os.TempDir(), "microgravity-clipboard")
	}
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return "", fmt.Errorf("create clipboard dir: %w", err)
	}
	ts := time.Now()
	if r.now != nil {
		ts = r.now()
	}
	outPath := filepath.Join(outDir, fmt.Sprintf("clipboard-%d.png", ts.UnixNano()))

	var err error
	switch r.goos {
	case "windows":
		err = r.readWindows(ctx, outPath)
	case "darwin":
		err = r.readDarwin(ctx, outPath)
	default:
		err = r.readLinux(ctx, outPath)
	}
	if err != nil {
		_ = os.Remove(outPath)
		return "", err
	}

	info, statErr := os.Stat(outPath)
	if statErr != nil || info.Size() == 0 {
		_ = os.Remove(outPath)
		return "", ErrNoClipboardImage
	}
	return outPath, nil
}

func (r *ClipboardReader) readWindows(ctx context.Context, outPath string) error {
	escaped := strings.ReplaceAll(outPath, "'", "''")
	script := fmt.Sprintf(
		"$img = Get-Clipboard -Format Image; if ($null -eq $img) { Write-Output 'NO_IMAGE'; exit 2 }; $img.Save('%s', [System.Drawing.Imaging.ImageFormat]::Png)",
		escaped,
	)
	out, err := r.run(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", script)
	if err != nil {
		if strings.Contains(string(out), "NO_IMAGE") {
			return ErrNoClipboardImage
		}
		return fmt.Errorf("windows clipboard image read failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (r *ClipboardReader) readDarwin(ctx context.Context, outPath string) error {
	if _, err := r.lookPath("pngpaste"); err == nil {
		out, runErr := r.run(ctx, "pngpaste", outPath)
		if runErr == nil {
			return nil
		}
		lower := strings.ToLower(string(out))
		if strings.Contains(lower, "no image") || strings.Contains(lower, "could not") {
			return ErrNoClipboardImage
		}
		return fmt.Errorf("pngpaste failed: %w", runErr)
	}

	escaped := strings.ReplaceAll(outPath, `"`, `\"`)
	script := fmt.Sprintf(`try
set imgData to the clipboard as «class PNGf»
on error
return "NO_IMAGE"
end try
set outFile to open for access POSIX file "%s" with write permission
set eof of outFile to 0
write imgData to outFile
close access outFile`, escaped)
	out, err := r.run(ctx, "osascript", "-e", script)
	if err != nil {
		return fmt.Errorf("osascript clipboard read failed: %w", err)
	}
	if strings.Contains(string(out), "NO_IMAGE") {
		return ErrNoClipboardImage
	}
	return nil
}

func (r *ClipboardReader) readLinux(ctx context.Context, outPath string) error {
	if _, err := r.lookPath("wl-paste"); err == nil {
		data, runErr := r.run(ctx, "wl-paste", "--no-newline", "--type", "image/png")
		if runErr == nil && len(data) > 0 {
			return os.WriteFile(outPath, data, 0600)
		}
		return ErrNoClipboardImage
	}
	if _, err := r.lookPath("xclip"); err == nil {
		data, runErr := r.run(ctx, "xclip", "-selection", "clipboard", "-t", "image/png", "-o")
		if runErr == nil && len(data) > 0 {
			return os.WriteFile(outPath, data, 0600)
		}
		return ErrNoClipboardImage
	}
	return fmt.Errorf("no clipboard image utility found (install wl-paste or xclip)")
}
