package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeBackend struct {
	mu           sync.Mutex
	hosts        []HostInfo
	folders      []FolderInfo
	keys         []KeyInfo
	sessions     []SessionInfo
	approveReply bool
	approveHook  func(ctx context.Context, req ApprovalRequest) (bool, error)
	approvals    []ApprovalRequest
	execCalls    []string
	deleteCalls  []string
}

func (f *fakeBackend) ServerVersion() string { return "0.6.0-test" }

func (f *fakeBackend) ListHosts(_ context.Context, query, folder string, includeDeleted bool) ([]HostInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []HostInfo
	for _, h := range f.hosts {
		if h.Deleted && !includeDeleted {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(h.Name+h.Addr), strings.ToLower(query)) {
			continue
		}
		if folder != "" && !strings.Contains(strings.ToLower(h.Folder), strings.ToLower(folder)) {
			continue
		}
		out = append(out, h)
	}
	return out, nil
}

func (f *fakeBackend) GetHost(_ context.Context, ref string, includeDeleted bool) (HostDetail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.hosts {
		if h.Deleted && !includeDeleted {
			continue
		}
		if h.ID == ref || h.Name == ref {
			return HostDetail{HostInfo: h, RememberPassword: true, Monitor: true}, nil
		}
	}
	return HostDetail{}, context.DeadlineExceeded
}

func (f *fakeBackend) CreateHost(_ context.Context, req CreateHostRequest) (HostDetail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	port := req.Port
	if port == 0 {
		port = 22
	}
	name := req.Name
	if name == "" {
		name = req.Addr
	}
	auth := req.Auth
	if auth == "" {
		auth = "password"
	}
	h := HostInfo{ID: "h-new", Name: name, Addr: req.Addr, Port: port, User: req.User, Auth: auth, Notes: req.Notes, Folder: req.Folder}
	f.hosts = append(f.hosts, h)
	return HostDetail{HostInfo: h, RememberPassword: true, Monitor: true}, nil
}

func (f *fakeBackend) UpdateHost(_ context.Context, req UpdateHostRequest) (HostDetail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, h := range f.hosts {
		if h.ID == req.Host || h.Name == req.Host {
			if req.Name != nil {
				h.Name = *req.Name
			}
			if req.Notes != nil {
				h.Notes = *req.Notes
			}
			f.hosts[i] = h
			return HostDetail{HostInfo: h, RememberPassword: true, Monitor: true}, nil
		}
	}
	return HostDetail{}, context.DeadlineExceeded
}

func (f *fakeBackend) DeleteHost(_ context.Context, ref string, permanent bool) (DeleteHostResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleteCalls = append(f.deleteCalls, ref)
	for i, h := range f.hosts {
		if h.ID == ref || h.Name == ref {
			if permanent {
				f.hosts = append(f.hosts[:i], f.hosts[i+1:]...)
			} else {
				f.hosts[i].Deleted = true
			}
			return DeleteHostResult{HostID: h.ID, Name: h.Name, Target: h.User + "@" + h.Addr, Permanent: permanent, Deleted: true, Restorable: !permanent}, nil
		}
	}
	return DeleteHostResult{}, context.DeadlineExceeded
}

func (f *fakeBackend) RestoreHost(_ context.Context, ref string) (HostDetail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, h := range f.hosts {
		if h.Deleted && (h.ID == ref || h.Name == ref) {
			f.hosts[i].Deleted = false
			return HostDetail{HostInfo: f.hosts[i], RememberPassword: true, Monitor: true}, nil
		}
	}
	return HostDetail{}, context.DeadlineExceeded
}

func (f *fakeBackend) ListFolders(_ context.Context, _ string) ([]FolderInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.folders, nil
}

func (f *fakeBackend) ListKeys(_ context.Context, _ string) ([]KeyInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.keys, nil
}

func (f *fakeBackend) ListSessions(_ context.Context) ([]SessionInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sessions, nil
}

func (f *fakeBackend) ResolveHost(_ context.Context, ref string) (HostInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.hosts {
		if h.ID == ref || h.Name == ref {
			return h, nil
		}
	}
	return HostInfo{}, context.DeadlineExceeded
}

func (f *fakeBackend) ApproveDangerous(ctx context.Context, req ApprovalRequest) (bool, error) {
	f.mu.Lock()
	f.approvals = append(f.approvals, req)
	hook := f.approveHook
	reply := f.approveReply
	f.mu.Unlock()
	if hook != nil {
		return hook(ctx, req)
	}
	return reply, nil
}

func (f *fakeBackend) Exec(_ context.Context, hostID, command, cwd string, _ time.Duration) (ExecResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execCalls = append(f.execCalls, hostID+":"+command)
	return ExecResult{ExitCode: 0, Stdout: "ran:" + command + "@" + cwd}, nil
}

func (f *fakeBackend) SFTPList(_ context.Context, _, dirPath string) (SFTPListResult, error) {
	return SFTPListResult{Path: dirPath, Entries: []SFTPEntry{{Name: "app.conf", Type: "file", Size: 42}}}, nil
}

func (f *fakeBackend) SFTPRead(_ context.Context, _, filePath string, startLine, _ int) (SFTPReadResult, error) {
	return SFTPReadResult{Path: filePath, StartLine: max(startLine, 1), EndLine: 1, TotalLines: 1, Content: "hello=world"}, nil
}

func sendStdio(t *testing.T, w io.Writer, r *bufio.Reader, msg any) string {
	t.Helper()
	b, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
	line, err := r.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(line)
}

func TestServerLocalSocketAndStdioBridge(t *testing.T) {
	sockPath := DefaultSocketPath(t.TempDir())
	fb := &fakeBackend{
		hosts: []HostInfo{
			{ID: "h1", Name: "web-1", Addr: "10.0.0.1", Port: 22, User: "root", Auth: "key", Connected: true},
		},
		sessions: []SessionInfo{
			{SessionID: 1, HostID: "h1", Name: "web-1", Target: "root@10.0.0.1:22", Status: "connected", Connected: true, Cwd: "/srv"},
		},
	}
	audit := NewAuditLog(nil)
	sv, err := Start(sockPath, fb, audit)
	if err != nil {
		t.Fatal(err)
	}
	defer sv.Close()

	// Socket permissions must be restricted to the current user (0600) on Unix.
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(sockPath)
		if err != nil {
			t.Fatal(err)
		}
		if perm := fi.Mode().Perm(); perm != 0o600 {
			t.Fatalf("socket perm = %o, want 0600", perm)
		}
	}

	// Second live server on the same socket path must fail instead of clobbering.
	if _, err := Start(sockPath, fb, nil); err == nil {
		t.Fatal("expected second Start on active socket to fail")
	}

	// Interactive stdio bridge pipe.
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	bridgeErr := make(chan error, 1)
	go func() {
		bridgeErr <- RunStdioBridge(context.Background(), sockPath, "0.6.0-test", inR, outW)
		_ = outW.Close()
	}()
	br := bufio.NewReader(outR)

	// 1. initialize + notification.
	raw := sendStdio(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"protocolVersion": ProtocolVersion},
	})
	if !strings.Contains(raw, `"name":"finallyshell"`) {
		t.Fatalf("initialize = %s", raw)
	}
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n")

	// 2. tools/list returns all SSH/SFTP and host CRUD tools.
	raw = sendStdio(t, inW, br, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	for _, want := range []string{
		"list_hosts", "get_host", "create_host", "update_host", "delete_host", "restore_host",
		"list_folders", "list_keys", "list_sessions", "ssh_exec", "sftp_list", "sftp_read",
	} {
		if !strings.Contains(raw, `"`+want+`"`) {
			t.Errorf("tools/list missing %q: %s", want, raw)
		}
	}

	// 3. Safe ssh_exec runs automatically without triggering ApproveDangerous.
	raw = sendStdio(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{
			"name":      "ssh_exec",
			"arguments": map[string]any{"host": "web-1", "command": "df -h", "cwd": "/srv"},
		},
	})
	if !strings.Contains(raw, "ran:df -h@/srv") || len(fb.approvals) != 0 {
		t.Fatalf("safe exec unexpected: body=%s approvals=%d", raw, len(fb.approvals))
	}

	// 4. Dangerous ssh_exec denied by user must NOT execute.
	fb.approveReply = false
	raw = sendStdio(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "tools/call",
		"params": map[string]any{
			"name":      "ssh_exec",
			"arguments": map[string]any{"host": "web-1", "command": "rm -rf /tmp/foo"},
		},
	})
	if !strings.Contains(raw, `"isError":true`) || len(fb.approvals) != 1 || len(fb.execCalls) != 1 {
		t.Fatalf("denied dangerous command: body=%s approvals=%d execCalls=%v", raw, len(fb.approvals), fb.execCalls)
	}

	// 5. Dangerous ssh_exec approved by user executes cleanly.
	fb.approveReply = true
	raw = sendStdio(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 5, "method": "tools/call",
		"params": map[string]any{
			"name":      "ssh_exec",
			"arguments": map[string]any{"host": "web-1", "command": "rm -rf /tmp/foo"},
		},
	})
	if !strings.Contains(raw, "ran:rm -rf /tmp/foo@") || len(fb.execCalls) != 2 {
		t.Fatalf("approved dangerous command did not execute: body=%s execCalls=%v", raw, fb.execCalls)
	}

	_ = inW.Close()
	if err := <-bridgeErr; err != nil {
		t.Fatalf("bridge exited with error: %v", err)
	}

	// Close removes the socket file cleanly.
	if err := sv.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Fatalf("socket file still exists after Close: %v", err)
	}
}

func TestStdioBridgeOfflineThenOnlineAndCancellation(t *testing.T) {
	sockPath := DefaultSocketPath(t.TempDir())
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	bridgeCtx, bridgeCancel := context.WithCancel(context.Background())
	defer bridgeCancel()

	bridgeDone := make(chan error, 1)
	go func() {
		bridgeDone <- RunStdioBridge(bridgeCtx, sockPath, "0.6.0-test", inR, outW)
		_ = outW.Close()
	}()
	br := bufio.NewReader(outR)

	// While Finallyshell is offline, initialize & tools/list still succeed cleanly.
	raw := sendStdio(t, inW, br, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"})
	if !strings.Contains(raw, `"name":"finallyshell"`) {
		t.Fatalf("offline initialize = %s", raw)
	}
	raw = sendStdio(t, inW, br, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	if !strings.Contains(raw, `"ssh_exec"`) {
		t.Fatalf("offline tools/list = %s", raw)
	}
	// tools/call while offline returns an actionable error message.
	raw = sendStdio(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{"name": "list_hosts", "arguments": map[string]any{}},
	})
	if !strings.Contains(raw, `"isError":true`) || !strings.Contains(raw, "Options › MCP") {
		t.Fatalf("offline tools/call = %s", raw)
	}

	// Now Finallyshell starts serving on sockPath: next tool call connects seamlessly!
	approvalStarted := make(chan struct{}, 1)
	approvalCanceled := make(chan struct{}, 1)
	fb := &fakeBackend{
		hosts: []HostInfo{{ID: "h1", Name: "prod", Addr: "10.0.0.1", Port: 22, User: "root", Auth: "key"}},
		approveHook: func(ctx context.Context, _ ApprovalRequest) (bool, error) {
			select {
			case approvalStarted <- struct{}{}:
			default:
			}
			<-ctx.Done()
			select {
			case approvalCanceled <- struct{}{}:
			default:
			}
			return false, ctx.Err()
		},
	}
	sv, err := Start(sockPath, fb, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sv.Close()

	raw = sendStdio(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "tools/call",
		"params": map[string]any{"name": "list_hosts", "arguments": map[string]any{}},
	})
	if !strings.Contains(raw, `\"prod\"`) {
		t.Fatalf("online reconnect list_hosts = %s", raw)
	}

	// Start a blocking dangerous command, then cancel it via notifications/cancelled.
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"ssh_exec","arguments":{"host":"prod","command":"rm -rf /tmp/x"}}}`+"\n")
	select {
	case <-approvalStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("ApproveDangerous did not start")
	}
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":5}}`+"\n")
	select {
	case <-approvalCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("notifications/cancelled did not cancel ApproveDangerous")
	}
	raw, err = br.ReadString('\n')
	if err != nil || !strings.Contains(raw, `"id":5`) || !strings.Contains(raw, `"isError":true`) {
		t.Fatalf("cancelled response = (%q, %v)", raw, err)
	}

	_ = inW.Close()
	if err := <-bridgeDone; err != nil {
		t.Fatalf("bridge error: %v", err)
	}
}

func TestSingleShotPipedStdioAndConfigSnippet(t *testing.T) {
	sockPath := DefaultSocketPath(t.TempDir())
	fb := &fakeBackend{hosts: []HostInfo{{ID: "h1", Name: "alpha", Addr: "1.2.3.4", Port: 22, User: "u", Auth: "key"}}}
	sv, err := Start(sockPath, fb, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sv.Close()

	// Single-shot piped stdin (immediate EOF after sending request) must still flush the response.
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_hosts","arguments":{}}}` + "\n")
	var out bytes.Buffer
	if err := RunStdioBridge(context.Background(), sockPath, "0.6.0", in, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "alpha") {
		t.Fatalf("single-shot stdio output = %q", out.String())
	}

	// ConfigSnippet & StdioCommand formatting.
	exe := filepath.Join("/Applications/Finallyshell.app/Contents/MacOS", "Finallyshell")
	cfg := ConfigSnippet(exe)
	if !strings.Contains(cfg, `"command": "`+exe+`"`) || !strings.Contains(cfg, `"--mcp-stdio"`) {
		t.Fatalf("ConfigSnippet = %s", cfg)
	}
	if got := StdioCommand("/path/with space/Finallyshell"); got != `'/path/with space/Finallyshell' --mcp-stdio` {
		t.Fatalf("StdioCommand(space) = %q", got)
	}
}

func TestStdioBridgeAutoLaunchOnlyOnLiveMethods(t *testing.T) {
	sockPath := DefaultSocketPath(t.TempDir())
	fb := &fakeBackend{hosts: []HostInfo{{ID: "h1", Name: "auto-host", Addr: "10.1.2.3", Port: 22, User: "root", Auth: "key"}}}

	var (
		launchCalls int
		sv          *Server
	)
	t.Cleanup(func() {
		if sv != nil {
			_ = sv.Close()
		}
	})

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- RunStdioBridgeWithOptions(context.Background(), sockPath, "0.6.0-test", inR, outW, StdioOptions{
			AutoLaunch: func(context.Context) error {
				launchCalls++
				var err error
				sv, err = Start(sockPath, fb, nil)
				return err
			},
		})
		_ = outW.Close()
	}()
	br := bufio.NewReader(outR)

	// initialize, ping, and tools/list must NOT trigger AutoLaunch.
	_ = sendStdio(t, inW, br, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"})
	_ = sendStdio(t, inW, br, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "ping"})
	_ = sendStdio(t, inW, br, map[string]any{"jsonrpc": "2.0", "id": 3, "method": "tools/list"})
	if launchCalls != 0 {
		t.Fatalf("AutoLaunch called %d times on metadata methods, want 0", launchCalls)
	}

	// tools/call triggers AutoLaunch once and transparently succeeds on the same request.
	raw := sendStdio(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "tools/call",
		"params": map[string]any{"name": "list_hosts", "arguments": map[string]any{}},
	})
	if launchCalls != 1 {
		t.Fatalf("AutoLaunch calls = %d, want 1", launchCalls)
	}
	if !strings.Contains(raw, "auto-host") {
		t.Fatalf("list_hosts after auto-launch = %s", raw)
	}

	// Subsequent tools/call reuses live connection without calling AutoLaunch again.
	raw = sendStdio(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 5, "method": "tools/call",
		"params": map[string]any{"name": "list_hosts", "arguments": map[string]any{}},
	})
	if launchCalls != 1 || !strings.Contains(raw, "auto-host") {
		t.Fatalf("second call launchCalls=%d raw=%s", launchCalls, raw)
	}

	_ = inW.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestStdioBridgeExitsOnCancelWhileStdinBlocks(t *testing.T) {
	inR, inW := io.Pipe()
	defer inW.Close()
	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan error, 1)
	go func() {
		done <- RunStdioBridge(ctx, DefaultSocketPath(t.TempDir()), "0.6.0-test", inR, io.Discard)
	}()

	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("unexpected error on cancel: %v", err)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("RunStdioBridge hung after ctx cancel while stdin blocked")
	}
}

func TestServerHostCRUDApprovalAndAuditSanitization(t *testing.T) {
	sockPath := DefaultSocketPath(t.TempDir())
	fb := &fakeBackend{
		hosts: []HostInfo{
			{ID: "h1", Name: "web-1", Addr: "10.0.0.1", Port: 22, User: "root", Auth: "password"},
		},
		folders: []FolderInfo{
			{ID: "f1", Name: "Prod", Path: "Prod", HostCount: 1},
		},
		keys: []KeyInfo{
			{ID: "k1", Name: "deploy", Type: "ED25519", Bits: 256, Fingerprint: "SHA256:abc"},
		},
	}
	audit := NewAuditLog(nil)
	sv, err := Start(sockPath, fb, audit)
	if err != nil {
		t.Fatal(err)
	}
	defer sv.Close()

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	bridgeDone := make(chan error, 1)
	go func() {
		bridgeDone <- RunStdioBridge(context.Background(), sockPath, "0.6.0-test", inR, outW)
		_ = outW.Close()
	}()
	br := bufio.NewReader(outR)

	// create_host with secret password must NOT leak password into response or audit log.
	const secretPW = "super-secret-create-pw-999"
	raw := sendStdio(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{
			"name": "create_host",
			"arguments": map[string]any{
				"name":     "db-1",
				"addr":     "10.0.0.9",
				"user":     "postgres",
				"password": secretPW,
			},
		},
	})
	if strings.Contains(raw, `"isError":true`) || !strings.Contains(raw, "db-1") {
		t.Fatalf("create_host = %s", raw)
	}
	if strings.Contains(raw, secretPW) {
		t.Fatalf("create_host leaked password in response: %s", raw)
	}

	// update_host with secret password must NOT leak password into audit log.
	const updatedPW = "super-secret-update-pw-888"
	raw = sendStdio(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{
			"name": "update_host",
			"arguments": map[string]any{
				"host":     "h-new",
				"notes":    "primary db",
				"password": updatedPW,
			},
		},
	})
	if strings.Contains(raw, `"isError":true`) || !strings.Contains(raw, "primary db") {
		t.Fatalf("update_host = %s", raw)
	}
	for _, e := range audit.Entries() {
		if strings.Contains(e.Detail, secretPW) || strings.Contains(e.Detail, updatedPW) {
			t.Fatalf("audit entry leaked secret: %+v", e)
		}
	}

	// list_folders and list_keys return metadata cleanly.
	raw = sendStdio(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{"name": "list_folders", "arguments": map[string]any{}},
	})
	if strings.Contains(raw, `"isError":true`) || !strings.Contains(raw, "Prod") {
		t.Fatalf("list_folders = %s", raw)
	}
	raw = sendStdio(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "tools/call",
		"params": map[string]any{"name": "list_keys", "arguments": map[string]any{}},
	})
	if strings.Contains(raw, `"isError":true`) || !strings.Contains(raw, "SHA256:abc") {
		t.Fatalf("list_keys = %s", raw)
	}

	// Soft delete_host runs without approval, then restore_host brings it back.
	raw = sendStdio(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 5, "method": "tools/call",
		"params": map[string]any{"name": "delete_host", "arguments": map[string]any{"host": "h-new"}},
	})
	if strings.Contains(raw, `"isError":true`) || len(fb.approvals) != 0 {
		t.Fatalf("soft delete_host = %s approvals=%d", raw, len(fb.approvals))
	}
	raw = sendStdio(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 6, "method": "tools/call",
		"params": map[string]any{"name": "restore_host", "arguments": map[string]any{"host": "h-new"}},
	})
	if strings.Contains(raw, `"isError":true`) || !strings.Contains(raw, "db-1") {
		t.Fatalf("restore_host = %s", raw)
	}

	// Permanent delete_host denied -> blocked, does not call DeleteHost.
	fb.approveReply = false
	raw = sendStdio(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 7, "method": "tools/call",
		"params": map[string]any{"name": "delete_host", "arguments": map[string]any{"host": "h-new", "permanent": true}},
	})
	if !strings.Contains(raw, `"isError":true`) || !strings.Contains(raw, "rejected by user") {
		t.Fatalf("denied permanent delete = %s", raw)
	}
	if len(fb.approvals) != 1 || fb.approvals[0].Match.Rule != DangerRuleDeleteHostPermanent {
		t.Fatalf("approvals = %+v", fb.approvals)
	}
	if len(fb.deleteCalls) != 1 {
		t.Fatalf("DeleteHost should not have been called on deny: %v", fb.deleteCalls)
	}

	// Permanent delete_host approved -> calls DeleteHost with resolved ID.
	fb.approveReply = true
	raw = sendStdio(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 8, "method": "tools/call",
		"params": map[string]any{"name": "delete_host", "arguments": map[string]any{"host": "db-1", "permanent": true}},
	})
	if strings.Contains(raw, `"isError":true`) || !strings.Contains(raw, `\"permanent\": true`) {
		t.Fatalf("approved permanent delete = %s", raw)
	}
	if len(fb.deleteCalls) != 2 || fb.deleteCalls[1] != "h-new" {
		t.Fatalf("DeleteHost calls = %v, want second call with resolved ID h-new", fb.deleteCalls)
	}

	_ = inW.Close()
	if err := <-bridgeDone; err != nil {
		t.Fatal(err)
	}
}
