package probe

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

var ErrResvgUnavailable = errors.New("resvg binary not found in PATH")

const (
	maxRenderedPNGBytes = 4 << 20 // 4 MiB
	maxStderrBytes      = 4096
)

type SVGRenderer interface {
	RenderPNG(ctx context.Context, svg string) ([]byte, error)
}

// ResvgRenderer renders SVG to PNG via resvg CLI with concurrency cap, timeout, and bounded I/O.
type ResvgRenderer struct {
	Binary string
	Width  int
	Height int
	sem    chan struct{}
}

func NewResvgRenderer(binary string) *ResvgRenderer {
	bin := strings.TrimSpace(binary)
	if bin == "" {
		bin = "resvg"
	}
	return &ResvgRenderer{
		Binary: bin,
		Width:  768,
		Height: 480,
		sem:    make(chan struct{}, 2), // cap concurrent renders to protect 512MB container RAM
	}
}

func (r *ResvgRenderer) RenderPNG(ctx context.Context, svg string) ([]byte, error) {
	if _, err := exec.LookPath(r.Binary); err != nil {
		return nil, ErrResvgUnavailable
	}

	// Start render timeout BEFORE waiting on semaphore so total render latency is strictly bounded to 12s.
	renderCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	select {
	case r.sem <- struct{}{}:
		defer func() { <-r.sem }()
	case <-renderCtx.Done():
		return nil, renderCtx.Err()
	}

	tmpDir, err := os.MkdirTemp("", "sub2hub-resvg-*")
	if err != nil {
		return nil, fmt.Errorf("create temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	inPath := filepath.Join(tmpDir, "input.svg")
	outPath := filepath.Join(tmpDir, "output.png")
	if err := os.WriteFile(inPath, []byte(svg), 0o600); err != nil {
		return nil, fmt.Errorf("write temp svg: %w", err)
	}

	cmd := exec.CommandContext(
		renderCtx,
		r.Binary,
		"--width", fmt.Sprintf("%d", r.Width),
		"--height", fmt.Sprintf("%d", r.Height),
		inPath,
		outPath,
	)
	stderrBuf := &limitedBuffer{max: maxStderrBytes}
	cmd.Stderr = stderrBuf
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("resvg failed: %w (%s)", err, strings.TrimSpace(stderrBuf.String()))
	}

	f, err := os.Open(outPath)
	if err != nil {
		return nil, fmt.Errorf("open rendered png: %w", err)
	}
	defer f.Close()

	pngBytes, err := io.ReadAll(io.LimitReader(f, maxRenderedPNGBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read rendered png: %w", err)
	}
	if len(pngBytes) == 0 {
		return nil, errors.New("resvg produced empty png")
	}
	if len(pngBytes) > maxRenderedPNGBytes {
		return nil, errors.New("rendered png exceeded 4 MiB safety limit")
	}
	return pngBytes, nil
}

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	rem := l.max - l.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			l.buf.Write(p[:rem])
		} else {
			l.buf.Write(p)
		}
	}
	return len(p), nil
}

func (l *limitedBuffer) String() string {
	return l.buf.String()
}
