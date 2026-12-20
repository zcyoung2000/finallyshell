package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"finallyshell/internal/config"
	"finallyshell/internal/mcp"
	"finallyshell/internal/sshtest"
	"finallyshell/locales"

	"github.com/egoist/mygo/ui"
)

func mcpCall(t *testing.T, sockPath, tool string, args map[string]any) (string, bool) {
	t.Helper()
	payload := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      tool,
			"arguments": args,
		},
	}
	b, _ := json.Marshal(payload)
	var out bytes.Buffer
	if err := mcp.RunStdioBridge(context.Background(), sockPath, "0.6.0-test", bytes.NewReader(append(b, '\n')), &out); err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &parsed); err != nil {
		t.Fatalf("decode stdio output %q: %v", out.String(), err)
	}
	text := ""
	if len(parsed.Result.Content) > 0 {
		text = parsed.Result.Content[0].Text
	}
	return text, parsed.Result.IsError
}

// TestMCPEndToEndSSHAndApproval runs a full stdio -> local Unix socket -> App
// MCP flow against an in-process SSH+SFTP server: host scope filtering, safe
// ssh_exec, sftp_list/sftp_read, and UI approval modal for dangerous commands.
func TestMCPEndToEndSSHAndApproval(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "hello.txt"), []byte("line1\nline2\nline3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "bin.dat"), []byte{0x00, 0x01, 0x02, 0xff}, 0o600); err != nil {
		t.Fatal(err)
	}

	sshSrv := sshtest.StartSFTP(t, home)
	sshSrv.SetExecHandler(func(cmd string, stdout, stderr io.Writer) int {
		if strings.Contains(cmd, "fail-me") {
			_, _ = io.WriteString(stderr, "boom\n")
			return 42
		}
		_, _ = io.WriteString(stdout, "exec-ok:"+cmd+"\n")
		return 0
	})

	a, p := testApp(t)
	t.Cleanup(a.CloseAll)

	h1 := &config.Host{ID: "h-ssh", Name: "prod-1", Addr: sshSrv.Host, Port: sshSrv.Port, User: "tester", Auth: config.AuthPassword}
	h2 := &config.Host{ID: "h-other", Name: "staging-2", Addr: "10.0.0.2", Port: 22, User: "dev", Auth: config.AuthPassword}
	a.hosts.Add(h1)
	a.hosts.Add(h2)
	a.passwords[h1.ID] = sshtest.Password

	tt := ui.NewTester(a.View, 1280, 820)
	p.tt = tt
	tt.Frame()

	sockPath := mcp.DefaultSocketPath(t.TempDir())
	a.settings.MCPEnabled = true
	a.startMCPOnSocket(sockPath)
	if a.mcp.err != nil || a.mcp.server == nil {
		t.Fatalf("MCP server failed to start: %v", a.mcp.err)
	}

	// Helper running a stdio MCP call concurrently while pumping a.post on this test goroutine.
	runWithUI := func(fn func()) {
		done := make(chan struct{})
		go func() {
			defer close(done)
			fn()
		}()
		deadline := time.Now().Add(5 * time.Second)
		for {
			p.drain()
			if a.mcp.hostKeyQ != nil {
				a.mcp.hostKeyQ.Answer <- true
				a.mcp.hostKeyQ = nil
			}
			select {
			case <-done:
				return
			default:
				if time.Now().After(deadline) {
					t.Fatal("timed out waiting for MCP call")
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
	}

	// 1. Default host scope ("all"): both hosts appear, no password leaked.
	var text string
	var isErr bool
	runWithUI(func() { text, isErr = mcpCall(t, sockPath, "list_hosts", map[string]any{}) })
	if isErr || !strings.Contains(text, "prod-1") || !strings.Contains(text, "staging-2") {
		t.Fatalf("list_hosts(all) = (%q, err=%v)", text, isErr)
	}
	if strings.Contains(text, sshtest.Password) {
		t.Fatal("list_hosts leaked password!")
	}

	// 1b. list_sessions returns an empty array when no SSH tab is open.
	runWithUI(func() { text, isErr = mcpCall(t, sockPath, "list_sessions", map[string]any{}) })
	if isErr || !strings.Contains(text, `"sessions"`) {
		t.Fatalf("list_sessions = (%q, err=%v)", text, isErr)
	}

	// 2. Selected host scope: only checked host is exposed and callable.
	a.settings.MCPHostMode = config.MCPHostsSelected
	a.settings.MCPAllowedHosts = config.NewNames(h1.ID)
	runWithUI(func() { text, isErr = mcpCall(t, sockPath, "list_hosts", map[string]any{}) })
	if isErr || !strings.Contains(text, "prod-1") || strings.Contains(text, "staging-2") {
		t.Fatalf("list_hosts(selected) = (%q, err=%v)", text, isErr)
	}
	runWithUI(func() {
		text, isErr = mcpCall(t, sockPath, "ssh_exec", map[string]any{"host": "staging-2", "command": "uname"})
	})
	if !isErr {
		t.Fatalf("expected error for disallowed host staging-2, got %q", text)
	}

	// 3. Safe ssh_exec against in-process SSH server (dials in background & pools).
	runWithUI(func() {
		text, isErr = mcpCall(t, sockPath, "ssh_exec", map[string]any{"host": "prod-1", "command": "uptime", "cwd": "/srv/app"})
	})
	if isErr || !strings.Contains(text, "exec-ok:cd '/srv/app' && uptime") {
		t.Fatalf("ssh_exec safe = (%q, err=%v)", text, isErr)
	}
	if a.mcpPoolCount() != 1 {
		t.Errorf("pool count = %d, want 1", a.mcpPoolCount())
	}

	// 4. Non-zero exit code returned cleanly.
	runWithUI(func() {
		text, isErr = mcpCall(t, sockPath, "ssh_exec", map[string]any{"host": "prod-1", "command": "fail-me"})
	})
	if isErr || !strings.Contains(text, `"exit_code": 42`) || !strings.Contains(text, "boom") {
		t.Fatalf("ssh_exec exit 42 = (%q, err=%v)", text, isErr)
	}

	// 5. sftp_list and sftp_read over the pooled connection.
	runWithUI(func() {
		text, isErr = mcpCall(t, sockPath, "sftp_list", map[string]any{"host": "prod-1", "path": home})
	})
	if isErr || !strings.Contains(text, "hello.txt") {
		t.Fatalf("sftp_list = (%q, err=%v)", text, isErr)
	}
	runWithUI(func() {
		text, isErr = mcpCall(t, sockPath, "sftp_read", map[string]any{"host": "prod-1", "path": filepath.Join(home, "hello.txt"), "start_line": 2, "max_lines": 1})
	})
	if isErr || !strings.Contains(text, `"content": "line2"`) {
		t.Fatalf("sftp_read = (%q, err=%v)", text, isErr)
	}
	runWithUI(func() {
		text, isErr = mcpCall(t, sockPath, "sftp_read", map[string]any{"host": "prod-1", "path": filepath.Join(home, "bin.dat")})
	})
	if !isErr || !strings.Contains(text, "binary") {
		t.Fatalf("sftp_read binary expected error, got (%q, err=%v)", text, isErr)
	}

	waitDone := func(ch <-chan struct{}) {
		dl := time.Now().Add(5 * time.Second)
		for {
			p.drain()
			select {
			case <-ch:
				return
			default:
				if time.Now().After(dl) {
					t.Fatal("timed out waiting for MCP call completion")
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
	}

	// 6. Dangerous command shows the UI modal; clicking Deny blocks execution.
	callDone := make(chan struct{})
	go func() {
		defer close(callDone)
		text, isErr = mcpCall(t, sockPath, "ssh_exec", map[string]any{"host": "prod-1", "command": "rm -rf /tmp/danger"})
	}()
	deadline := time.Now().Add(5 * time.Second)
	for a.pendingMCPApproval() == nil {
		p.drain()
		if time.Now().After(deadline) {
			t.Fatal("dangerous command did not raise UI approval dialog")
		}
		time.Sleep(5 * time.Millisecond)
	}
	p.SetLocale("zh-Hans")
	tt.SetScale(2)
	tt.SetDark(true)
	tt.SetTitleBar(ui.TitleBar{Height: 40, Left: 68, Bottom: 26})
	tt.Frame()
	if !tt.HasText(locales.McpApproveTitle()) || !tt.HasText("rm -rf /tmp/danger") {
		t.Fatalf("approval modal missing text: %q", tt.Texts())
	}
	saveShot(t, tt, "preview-mcp-approval-dark.png")
	if err := tt.Click(locales.McpApproveDeny()); err != nil {
		t.Fatal(err)
	}
	waitDone(callDone)
	if !isErr || !strings.Contains(text, "rejected by user") {
		t.Fatalf("denied dangerous command result = (%q, err=%v)", text, isErr)
	}

	// 7. Dangerous command approved via UI executes cleanly.
	callDone = make(chan struct{})
	go func() {
		defer close(callDone)
		text, isErr = mcpCall(t, sockPath, "ssh_exec", map[string]any{"host": "prod-1", "command": "sudo reboot"})
	}()
	deadline = time.Now().Add(5 * time.Second)
	for a.pendingMCPApproval() == nil {
		p.drain()
		if time.Now().After(deadline) {
			t.Fatal("second dangerous command did not raise UI approval dialog")
		}
		time.Sleep(5 * time.Millisecond)
	}
	tt.Frame()
	if err := tt.Click(locales.McpApproveAllow()); err != nil {
		t.Fatal(err)
	}
	waitDone(callDone)
	if isErr || !strings.Contains(text, "exec-ok:sudo reboot") {
		t.Fatalf("approved dangerous command result = (%q, err=%v)", text, isErr)
	}
}

// TestOptionsMCPPage verifies the Options › MCP UI controls, host allowlist
// checkboxes, stdio copy buttons, and renders a Retina dark preview when SHOT_DIR is set.
func TestOptionsMCPPage(t *testing.T) {
	a, p := testApp(t)
	t.Cleanup(a.CloseAll)
	startHosts(a)
	p.SetLocale("zh-Hans")

	a.settings.MCPEnabled = true
	a.startMCPOnSocket(mcp.DefaultSocketPath(t.TempDir()))
	if a.mcp.server == nil {
		t.Fatalf("expected MCP server running: %v", a.mcp.err)
	}
	id1 := a.mcp.audit.Start("ssh_exec", "web-1", "docker ps --format '{{.Names}}'", false, nil)
	a.mcp.audit.Finish(id1, mcp.AuditOK, "web-1", 0, true, "")
	id2 := a.mcp.audit.Start("ssh_exec", "db-1", "rm -rf /var/lib/pg", true, nil)
	a.mcp.audit.Finish(id2, mcp.AuditDenied, "db-1", 0, false, "rejected by user")

	a.openOptions()
	a.optionsNav.Page = pageMCP
	optView := p.windows[WindowOptions].view
	tt := ui.NewTester(func(c *ui.Context) {
		optView(c)
		ui.Row(c).Absolute().Top(14).Left(16).Gap(8).PassThrough().Children(func() {
			for _, k := range [][2]string{{"#ff5f57", "#e0443e"}, {"#febc2e", "#dea123"}, {"#28c840", "#1aab29"}} {
				ui.Box(c).Size(12, 12).Radius(6).Background(ui.Hex(k[0])).Border(0.5, ui.Hex(k[1]))
			}
		})
	}, 820, 680)
	p.tt = tt
	tt.SetScale(2)
	tt.SetLocale("zh-Hans")
	tt.SetDark(true)
	tt.SetTitleBar(ui.TitleBar{Height: 40, Left: 68, Bottom: 26})
	tt.Frame()

	// Switch to selected-hosts mode and toggle a host checkbox.
	if err := tt.Click(locales.McpHostsSelected()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.settings.MCPHostMode != config.MCPHostsSelected {
		t.Fatalf("MCPHostMode = %q, want %q", a.settings.MCPHostMode, config.MCPHostsSelected)
	}
	if err := tt.Click("web-1"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !a.settings.MCPAllowedHosts.Has("id-web-1") {
		t.Fatalf("expected id-web-1 to be allowed, got %q", a.settings.MCPAllowedHosts)
	}
	saveShot(t, tt, "preview-options-mcp-stdio-dark.png")
	if err := tt.Click(locales.McpCopyCmd()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !strings.Contains(tt.Clipboard(), "--mcp-stdio") {
		t.Fatalf("clipboard command missing --mcp-stdio: %q", tt.Clipboard())
	}
	if err := tt.Click(locales.McpCopyConfig()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !strings.Contains(tt.Clipboard(), `"--mcp-stdio"`) || !strings.Contains(tt.Clipboard(), `"mcpServers"`) {
		t.Fatalf("clipboard config invalid: %q", tt.Clipboard())
	}
}
