package mcp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"finallyshell/internal/remotefs"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

const (
	// DefaultExecTimeout is used when ssh_exec does not specify timeout_sec.
	DefaultExecTimeout = 30 * time.Second
	// MaxExecTimeout caps ssh_exec timeout_sec.
	MaxExecTimeout = 300 * time.Second
	// DefaultMaxOutputBytes caps stdout and stderr individually so runaway
	// commands (e.g. tail -f or yes) cannot exhaust memory.
	DefaultMaxOutputBytes = 256 * 1024
	// DefaultMaxReadBytes caps sftp_read payload size.
	DefaultMaxReadBytes = 256 * 1024
	// DefaultMaxReadLines caps sftp_read lines when unspecified.
	DefaultMaxReadLines = 400
)

// ExecResult is returned by ssh_exec.
type ExecResult struct {
	HostID     string `json:"host_id"`
	HostName   string `json:"host_name"`
	ExitCode   int    `json:"exit_code"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	DurationMs int64  `json:"duration_ms"`
	Truncated  bool   `json:"truncated,omitempty"`
	TimedOut   bool   `json:"timed_out,omitempty"`
}

// cappedBuffer writes up to limit bytes and records truncation without failing.
type cappedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rem := b.limit - b.buf.Len()
	if rem > 0 {
		n := min(len(p), rem)
		b.buf.Write(p[:n])
		if n < len(p) {
			b.truncated = true
		}
	} else if len(p) > 0 {
		b.truncated = true
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *cappedBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}

// ShellQuote wraps s in POSIX single quotes so it can be safely passed to cd.
func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// ExecCommand runs command over a fresh SSH exec session on client, respecting
// ctx and timeout, capping output per stream to maxBytes.
func ExecCommand(ctx context.Context, client *ssh.Client, command, cwd string, timeout time.Duration, maxBytes int) (ExecResult, error) {
	if client == nil {
		return ExecResult{}, errors.New("ssh client is not connected")
	}
	if timeout <= 0 {
		timeout = DefaultExecTimeout
	}
	if timeout > MaxExecTimeout {
		timeout = MaxExecTimeout
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxOutputBytes
	}

	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	sess, err := client.NewSession()
	if err != nil {
		return ExecResult{}, fmt.Errorf("open ssh session: %w", err)
	}
	defer sess.Close()

	stdout := &cappedBuffer{limit: maxBytes}
	stderr := &cappedBuffer{limit: maxBytes}
	sess.Stdout = stdout
	sess.Stderr = stderr

	fullCmd := command
	if cwd = strings.TrimSpace(cwd); cwd != "" {
		fullCmd = "cd " + ShellQuote(cwd) + " && " + command
	}

	start := time.Now()
	if err := sess.Start(fullCmd); err != nil {
		return ExecResult{}, fmt.Errorf("start command: %w", err)
	}

	done := make(chan error, 1)
	go func() {
		done <- sess.Wait()
	}()

	var waitErr error
	timedOut := false
	select {
	case waitErr = <-done:
	case <-execCtx.Done():
		timedOut = errors.Is(execCtx.Err(), context.DeadlineExceeded)
		_ = sess.Signal(ssh.SIGKILL)
		_ = sess.Close()
		// Wait briefly for the Wait goroutine to unwind so it never leaks.
		select {
		case waitErr = <-done:
		case <-time.After(2 * time.Second):
			waitErr = execCtx.Err()
		}
	}

	res := ExecResult{
		Stdout:     stdout.String(),
		Stderr:     stderr.String(),
		DurationMs: time.Since(start).Milliseconds(),
		Truncated:  stdout.Truncated() || stderr.Truncated(),
		TimedOut:   timedOut,
	}

	if timedOut {
		res.ExitCode = -1
		return res, nil
	}
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if waitErr != nil {
		var exitErr *ssh.ExitError
		if errors.As(waitErr, &exitErr) {
			res.ExitCode = exitErr.ExitStatus()
			return res, nil
		}
		var missing *ssh.ExitMissingError
		if errors.As(waitErr, &missing) {
			res.ExitCode = -1
			return res, nil
		}
		return res, waitErr
	}
	return res, nil
}

// SFTPEntry describes one item returned by sftp_list.
type SFTPEntry struct {
	Name    string `json:"name"`
	Type    string `json:"type"` // "dir", "file", "symlink"
	Size    int64  `json:"size"`
	Mode    string `json:"mode"`
	ModTime string `json:"mod_time"`
	Broken  bool   `json:"broken,omitempty"`
}

// SFTPListResult is returned by sftp_list.
type SFTPListResult struct {
	HostID   string      `json:"host_id"`
	HostName string      `json:"host_name"`
	Path     string      `json:"path"`
	Entries  []SFTPEntry `json:"entries"`
}

// SFTPList lists remote entries in dirPath (defaults to the SFTP working dir).
func SFTPList(ctx context.Context, sc *sftp.Client, dirPath string) (SFTPListResult, error) {
	if sc == nil {
		return SFTPListResult{}, errors.New("sftp client is not available")
	}
	if err := ctx.Err(); err != nil {
		return SFTPListResult{}, err
	}
	dir := strings.TrimSpace(dirPath)
	if dir == "" || dir == "." {
		wd, err := sc.Getwd()
		if err != nil {
			return SFTPListResult{}, fmt.Errorf("get remote working directory: %w", err)
		}
		dir = wd
	} else if !path.IsAbs(dir) {
		wd, err := sc.Getwd()
		if err != nil {
			dir = path.Clean("/" + dir)
		} else {
			dir = path.Join(wd, dir)
		}
	} else {
		dir = path.Clean(dir)
	}

	entries, err := remotefs.ReadDir(sc, dir)
	if err != nil {
		return SFTPListResult{}, fmt.Errorf("read directory %s: %w", dir, err)
	}
	out := make([]SFTPEntry, 0, len(entries))
	for _, e := range entries {
		kind := "file"
		switch {
		case e.Link:
			kind = "symlink"
		case e.IsDir():
			kind = "dir"
		}
		out = append(out, SFTPEntry{
			Name:    e.Name,
			Type:    kind,
			Size:    e.Size,
			Mode:    e.Mode.String(),
			ModTime: e.ModTime.UTC().Format(time.RFC3339),
			Broken:  e.Broken,
		})
	}
	return SFTPListResult{Path: dir, Entries: out}, nil
}

// SFTPReadResult is returned by sftp_read.
type SFTPReadResult struct {
	HostID     string `json:"host_id"`
	HostName   string `json:"host_name"`
	Path       string `json:"path"`
	StartLine  int    `json:"start_line"`
	EndLine    int    `json:"end_line"`
	TotalLines int    `json:"total_lines"`
	Content    string `json:"content"`
	Truncated  bool   `json:"truncated,omitempty"`
}

// SFTPRead reads a remote text file over SFTP with line-range slicing and
// byte limits, rejecting binary files cleanly.
func SFTPRead(ctx context.Context, sc *sftp.Client, filePath string, startLine, maxLines, maxBytes int) (SFTPReadResult, error) {
	if sc == nil {
		return SFTPReadResult{}, errors.New("sftp client is not available")
	}
	if err := ctx.Err(); err != nil {
		return SFTPReadResult{}, err
	}
	filePath = strings.TrimSpace(filePath)
	if filePath == "" {
		return SFTPReadResult{}, errors.New("path is required")
	}
	if !path.IsAbs(filePath) {
		if wd, err := sc.Getwd(); err == nil {
			filePath = path.Join(wd, filePath)
		}
	}
	filePath = path.Clean(filePath)

	if startLine <= 0 {
		startLine = 1
	}
	if maxLines <= 0 {
		maxLines = DefaultMaxReadLines
	}
	if maxBytes <= 0 || maxBytes > DefaultMaxReadBytes {
		maxBytes = DefaultMaxReadBytes
	}

	f, err := sc.Open(filePath)
	if err != nil {
		return SFTPReadResult{}, fmt.Errorf("open %s: %w", filePath, err)
	}
	defer f.Close()

	// Read up to a reasonable ceiling (2 MiB) so line slicing works on medium
	// files while never exhausting memory on huge logs/binaries.
	const readCap = 2 * 1024 * 1024
	raw, err := io.ReadAll(io.LimitReader(f, readCap+1))
	if err != nil {
		return SFTPReadResult{}, fmt.Errorf("read %s: %w", filePath, err)
	}
	fileTruncated := false
	if len(raw) > readCap {
		raw = raw[:readCap]
		fileTruncated = true
	}

	// Detect binary content (NUL bytes or invalid UTF-8 ratio in prefix).
	sample := raw
	if len(sample) > 8192 {
		sample = sample[:8192]
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return SFTPReadResult{}, fmt.Errorf("%s appears to be a binary file", filePath)
	}
	if !utf8.Valid(sample) && len(sample) > 0 {
		// Allow trailing partial UTF-8 sequence when sliced at 8192.
		if len(sample) < 8192 || !utf8.Valid(sample[:len(sample)-4]) {
			return SFTPReadResult{}, fmt.Errorf("%s is not valid UTF-8 text", filePath)
		}
	}

	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	totalLines := len(lines)
	if totalLines == 0 || startLine > totalLines {
		return SFTPReadResult{
			Path:       filePath,
			StartLine:  startLine,
			EndLine:    startLine - 1,
			TotalLines: totalLines,
			Content:    "",
			Truncated:  fileTruncated,
		}, nil
	}

	endIdx := min(startLine-1+maxLines, totalLines)
	var b strings.Builder
	truncated := fileTruncated || endIdx < totalLines
	actualEnd := startLine - 1
	for i := startLine - 1; i < endIdx; i++ {
		line := lines[i]
		addLen := len(line)
		if b.Len() > 0 {
			addLen++
		}
		if b.Len()+addLen > maxBytes {
			truncated = true
			break
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(line)
		actualEnd = i + 1
	}

	return SFTPReadResult{
		Path:       filePath,
		StartLine:  startLine,
		EndLine:    actualEnd,
		TotalLines: totalLines,
		Content:    b.String(),
		Truncated:  truncated,
	}, nil
}
