package vision

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClipboardReader_WindowsSuccessAndNoImage(t *testing.T) {
	dir := t.TempDir()
	fixedNow := func() time.Time { return time.Unix(0, 123456) }

	reader := &ClipboardReader{
		goos: "windows",
		now:  fixedNow,
		run: func(_ context.Context, name string, args ...string) ([]byte, error) {
			assert.Equal(t, "powershell", name)
			expectedPath := filepath.Join(dir, "clipboard-123456.png")
			return nil, os.WriteFile(expectedPath, []byte("PNGDATA"), 0600)
		},
	}

	path, err := reader.ReadImage(context.Background(), dir)
	require.NoError(t, err)
	assert.FileExists(t, path)

	noImgReader := &ClipboardReader{
		goos: "windows",
		now:  fixedNow,
		run: func(_ context.Context, _ string, _ ...string) ([]byte, error) {
			return []byte("NO_IMAGE\n"), errors.New("exit status 2")
		},
	}
	_, err = noImgReader.ReadImage(context.Background(), dir)
	assert.ErrorIs(t, err, ErrNoClipboardImage)
}

func TestClipboardReader_DarwinAndLinux(t *testing.T) {
	dir := t.TempDir()
	fixedNow := func() time.Time { return time.Unix(0, 999) }

	macReader := &ClipboardReader{
		goos:     "darwin",
		now:      fixedNow,
		lookPath: func(file string) (string, error) { return "/opt/homebrew/bin/" + file, nil },
		run: func(_ context.Context, name string, args ...string) ([]byte, error) {
			assert.Equal(t, "pngpaste", name)
			return nil, os.WriteFile(args[0], []byte("PNG"), 0600)
		},
	}
	p, err := macReader.ReadImage(context.Background(), dir)
	require.NoError(t, err)
	assert.FileExists(t, p)

	linuxReader := &ClipboardReader{
		goos: "linux",
		now:  fixedNow,
		lookPath: func(file string) (string, error) {
			if file == "xclip" {
				return "/usr/bin/xclip", nil
			}
			return "", errors.New("not found")
		},
		run: func(_ context.Context, name string, args ...string) ([]byte, error) {
			assert.Equal(t, "xclip", name)
			return []byte("PNG-XCLIP"), nil
		},
	}
	p, err = linuxReader.ReadImage(context.Background(), dir)
	require.NoError(t, err)
	assert.FileExists(t, p)
}
