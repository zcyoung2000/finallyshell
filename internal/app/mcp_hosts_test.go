package app

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"finallyshell/internal/config"
	"finallyshell/internal/mcp"
	"finallyshell/internal/sshtest"
	"finallyshell/locales"

	"github.com/egoist/mygo/ui"
)

func startMCPTestHarness(t *testing.T) (*App, *fakePlatform, *ui.Tester, string, func(fn func())) {
	t.Helper()
	a, p := testApp(t)
	t.Cleanup(a.CloseAll)

	tt := ui.NewTester(a.View, 1280, 820)
	p.tt = tt
	tt.Frame()

	sockPath := mcp.DefaultSocketPath(t.TempDir())
	a.settings.MCPEnabled = true
	a.startMCPOnSocket(sockPath)
	if a.mcp.err != nil || a.mcp.server == nil {
		t.Fatalf("MCP server failed to start: %v", a.mcp.err)
	}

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
	return a, p, tt, sockPath, runWithUI
}

func waitSecretsIdle(t *testing.T, a *App, p *fakePlatform) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !a.secrets.queue.idle() {
		p.drain()
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for secret queue")
		}
		time.Sleep(5 * time.Millisecond)
	}
	p.drain()
}

// TestMCPHostCRUDAndLiveSSH exercises create_host, get_host, update_host,
// list_folders, list_keys, credential handling, proxy/tunnel validation, and
// immediate live ssh_exec against a host created via MCP.
func TestMCPHostCRUDAndLiveSSH(t *testing.T) {
	sshSrv := sshtest.StartSFTP(t, t.TempDir())
	sshSrv.SetExecHandler(func(cmd string, stdout, _ io.Writer) int {
		_, _ = io.WriteString(stdout, "ran:"+cmd+"\n")
		return 0
	})

	a, p, _, sockPath, runWithUI := startMCPTestHarness(t)
	a.keys.Keys = append(a.keys.Keys, &config.SSHKey{
		ID:          "k-deploy",
		Name:        "prod-deploy",
		Type:        "ED25519",
		Bits:        256,
		Fingerprint: "SHA256:deployfp",
		Encrypted:   true,
	})

	var saves int
	a.saveHosts = func(*config.Store) error { saves++; return nil }

	// 1. list_keys exposes managed key metadata only.
	var text string
	var isErr bool
	runWithUI(func() { text, isErr = mcpCall(t, sockPath, "list_keys", map[string]any{}) })
	if isErr || !strings.Contains(text, "prod-deploy") || !strings.Contains(text, "SHA256:deployfp") {
		t.Fatalf("list_keys = (%q, err=%v)", text, isErr)
	}

	// 2. create_host with nested folder auto-creation, password, tunnels, and terminal opts.
	runWithUI(func() {
		text, isErr = mcpCall(t, sockPath, "create_host", map[string]any{
			"name":          "edge-1",
			"addr":          sshSrv.Host,
			"port":          sshSrv.Port,
			"user":          "tester",
			"password":      sshtest.Password,
			"folder":        "Prod / Edge",
			"create_folder": true,
			"notes":         "edge node",
			"encoding":      "gbk",
			"backspace":     "ctrl-h",
			"delete":        "del",
			"tunnels": []map[string]any{
				{"kind": "local", "listen_port": 15432, "target_host": "127.0.0.1", "target_port": 5432},
				{"kind": "dynamic", "listen_port": 10808, "enabled": false},
			},
		})
	})
	if isErr {
		t.Fatalf("create_host failed: %s", text)
	}
	if strings.Contains(text, sshtest.Password) {
		t.Fatalf("create_host leaked password: %s", text)
	}
	var created mcp.HostDetail
	if err := json.Unmarshal([]byte(text), &created); err != nil {
		t.Fatalf("decode HostDetail: %v (%s)", err, text)
	}
	if created.ID == "" || created.Name != "edge-1" || created.Folder != "Prod / Edge" || created.Encoding != "gbk" || len(created.Tunnels) != 2 {
		t.Fatalf("unexpected HostDetail: %+v", created)
	}
	if created.Tunnels[0].Enabled != true || created.Tunnels[1].Enabled != false {
		t.Fatalf("unexpected tunnel enabled flags: %+v", created.Tunnels)
	}
	if saves != 1 {
		t.Fatalf("saves = %d, want 1", saves)
	}
	waitSecretsIdle(t, a, p)
	if got, ok, _ := p.SecretGet(hostSecretKey(created.ID, secretPassword)); !ok || got != sshtest.Password {
		t.Fatalf("credential store password = (%q, %v), want %q", got, ok, sshtest.Password)
	}

	// 3. list_folders reflects both created folders and accurate host_count.
	runWithUI(func() { text, isErr = mcpCall(t, sockPath, "list_folders", map[string]any{}) })
	if isErr || !strings.Contains(text, `"path": "Prod / Edge"`) || !strings.Contains(text, `"host_count": 1`) {
		t.Fatalf("list_folders = (%q, err=%v)", text, isErr)
	}

	// 4. Immediately execute an SSH command against the newly created host.
	runWithUI(func() {
		text, isErr = mcpCall(t, sockPath, "ssh_exec", map[string]any{"host": created.ID, "command": "hostname"})
	})
	if isErr || !strings.Contains(text, "ran:hostname") {
		t.Fatalf("ssh_exec on created host = (%q, err=%v)", text, isErr)
	}
	if a.mcpPoolCount() != 1 {
		t.Fatalf("pool count = %d, want 1", a.mcpPoolCount())
	}

	// 5. get_host returns full sanitized config.
	runWithUI(func() { text, isErr = mcpCall(t, sockPath, "get_host", map[string]any{"host": "edge-1"}) })
	if isErr || !strings.Contains(text, `"folder": "Prod / Edge"`) || strings.Contains(text, sshtest.Password) {
		t.Fatalf("get_host = (%q, err=%v)", text, isErr)
	}

	// 6. Partial update_host without password preserves saved password and keeps pool intact when only notes change.
	runWithUI(func() {
		text, isErr = mcpCall(t, sockPath, "update_host", map[string]any{
			"host":  "edge-1",
			"notes": "updated note",
		})
	})
	if isErr || !strings.Contains(text, "updated note") {
		t.Fatalf("update_host(notes) = (%q, err=%v)", text, isErr)
	}
	waitSecretsIdle(t, a, p)
	if got, ok, _ := p.SecretGet(hostSecretKey(created.ID, secretPassword)); !ok || got != sshtest.Password {
		t.Fatalf("partial update wiped password: (%q, %v)", got, ok)
	}
	if a.mcpPoolCount() != 1 {
		t.Fatalf("non-connection update should keep pooled conn, got %d", a.mcpPoolCount())
	}

	// 7. update_host with SOCKS5 proxy + proxy password stores proxy secret & evicts pool.
	runWithUI(func() {
		text, isErr = mcpCall(t, sockPath, "update_host", map[string]any{
			"host": created.ID,
			"proxy": map[string]any{
				"kind":     "socks5",
				"addr":     "127.0.0.1",
				"port":     1080,
				"user":     "proxyu",
				"password": "proxy-secret-value",
			},
		})
	})
	if isErr || !strings.Contains(text, `"kind": "socks5"`) || strings.Contains(text, "proxy-secret-value") {
		t.Fatalf("update_host(proxy) = (%q, err=%v)", text, isErr)
	}
	waitSecretsIdle(t, a, p)
	if got, ok, _ := p.SecretGet(hostSecretKey(created.ID, secretProxyPassword)); !ok || got != "proxy-secret-value" {
		t.Fatalf("proxy secret = (%q, %v)", got, ok)
	}
	if a.mcpPoolCount() != 0 {
		t.Fatalf("proxy update should evict pooled conn, got %d", a.mcpPoolCount())
	}

	// Clearing proxy removes stored proxy secret.
	runWithUI(func() {
		text, isErr = mcpCall(t, sockPath, "update_host", map[string]any{
			"host":  created.ID,
			"proxy": map[string]any{"kind": "none"},
		})
	})
	if isErr {
		t.Fatalf("update_host(clear proxy) = %s", text)
	}
	waitSecretsIdle(t, a, p)
	if _, ok, _ := p.SecretGet(hostSecretKey(created.ID, secretProxyPassword)); ok {
		t.Fatal("clearing proxy did not delete stored proxy password")
	}

	// 8. Switch auth to managed key (by name) -> sets KeyID/KeyFingerprint and deletes host password secret.
	runWithUI(func() {
		text, isErr = mcpCall(t, sockPath, "update_host", map[string]any{
			"host":   created.ID,
			"auth":   "key",
			"key_id": "prod-deploy",
			"folder": "", // move back to top level
		})
	})
	if isErr || !strings.Contains(text, `"key_id": "k-deploy"`) || !strings.Contains(text, `"key_name": "prod-deploy"`) {
		t.Fatalf("update_host(managed key) = (%q, err=%v)", text, isErr)
	}
	waitSecretsIdle(t, a, p)
	if _, ok, _ := p.SecretGet(hostSecretKey(created.ID, secretPassword)); ok {
		t.Fatal("switching from password to managed key did not remove stored host password")
	}
	if h := a.hosts.Host(created.ID); h.Folder != "" {
		t.Fatalf("expected folder cleared to root, got %q", h.Folder)
	}

	// 9. Create a second host using the first as jump host, then reject cycle back.
	runWithUI(func() {
		text, isErr = mcpCall(t, sockPath, "create_host", map[string]any{
			"name":  "inner-db",
			"addr":  "10.10.0.5",
			"user":  "db",
			"auth":  "agent",
			"proxy": map[string]any{"kind": "jump", "jump_host": "edge-1"},
		})
	})
	if isErr || !strings.Contains(text, `"jump_host_id": "`+created.ID+`"`) {
		t.Fatalf("create_host(jump) = (%q, err=%v)", text, isErr)
	}
	var inner mcp.HostDetail
	_ = json.Unmarshal([]byte(text), &inner)

	runWithUI(func() {
		text, isErr = mcpCall(t, sockPath, "update_host", map[string]any{
			"host":  created.ID,
			"proxy": map[string]any{"kind": "jump", "jump_host": inner.ID},
		})
	})
	if !isErr || !strings.Contains(text, "loop") {
		t.Fatalf("expected jump loop error, got (%q, err=%v)", text, isErr)
	}
}

// TestMCPHostDeleteRestoreAndApproval verifies soft-delete, include_deleted,
// restore_host, and UI approval gating for permanent host deletion.
func TestMCPHostDeleteRestoreAndApproval(t *testing.T) {
	a, p, tt, sockPath, runWithUI := startMCPTestHarness(t)

	bastion := &config.Host{ID: "h-bastion", Name: "bastion", Addr: "10.0.0.1", Port: 22, User: "ops", Auth: config.AuthPassword}
	appNode := &config.Host{
		ID: "h-app", Name: "app-1", Addr: "10.0.0.2", Port: 22, User: "app", Auth: config.AuthPassword,
		Proxy: &config.ProxyConfig{Kind: config.ProxyJump, JumpHost: "h-bastion"},
	}
	a.hosts.Add(bastion)
	a.hosts.Add(appNode)
	a.passwords[bastion.ID] = "bastion-pw"
	_ = p.SecretSet(hostSecretKey(bastion.ID, secretPassword), "bastion-pw")

	var text string
	var isErr bool

	// 1. Soft-delete bastion: no modal, reports jump_dependents, preserves secrets.
	runWithUI(func() { text, isErr = mcpCall(t, sockPath, "delete_host", map[string]any{"host": "bastion"}) })
	if isErr || !strings.Contains(text, `"restorable": true`) || !strings.Contains(text, "app-1") {
		t.Fatalf("soft delete = (%q, err=%v)", text, isErr)
	}
	if !bastion.Deleted() {
		t.Fatal("expected bastion to be soft-deleted")
	}

	// Default list_hosts omits deleted; include_deleted=true shows it.
	runWithUI(func() { text, isErr = mcpCall(t, sockPath, "list_hosts", map[string]any{}) })
	if isErr || strings.Contains(text, "h-bastion") {
		t.Fatalf("list_hosts should omit deleted host: %s", text)
	}
	runWithUI(func() {
		text, isErr = mcpCall(t, sockPath, "list_hosts", map[string]any{"include_deleted": true})
	})
	if isErr || !strings.Contains(text, "h-bastion") || !strings.Contains(text, `"deleted": true`) {
		t.Fatalf("list_hosts(include_deleted) = (%q, err=%v)", text, isErr)
	}

	// 2. restore_host brings bastion back.
	runWithUI(func() { text, isErr = mcpCall(t, sockPath, "restore_host", map[string]any{"host": "bastion"}) })
	if isErr || bastion.Deleted() {
		t.Fatalf("restore_host = (%q, err=%v) deleted=%v", text, isErr, bastion.Deleted())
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

	// 3. Permanent delete raises UI confirmation modal; Deny keeps host & secret intact.
	callDone := make(chan struct{})
	go func() {
		defer close(callDone)
		text, isErr = mcpCall(t, sockPath, "delete_host", map[string]any{"host": "bastion", "permanent": true})
	}()
	deadline := time.Now().Add(5 * time.Second)
	for a.pendingMCPApproval() == nil {
		p.drain()
		if time.Now().After(deadline) {
			t.Fatal("permanent delete did not raise UI approval dialog")
		}
		time.Sleep(5 * time.Millisecond)
	}
	tt.Frame()
	if !tt.HasText(locales.McpApproveDeleteTitle()) || !tt.HasText("bastion") {
		t.Fatalf("delete approval modal missing text: %q", tt.Texts())
	}
	if err := tt.Click(locales.McpApproveDeny()); err != nil {
		t.Fatal(err)
	}
	waitDone(callDone)
	if !isErr || !strings.Contains(text, "rejected by user") {
		t.Fatalf("denied permanent delete = (%q, err=%v)", text, isErr)
	}
	if a.hosts.Host(bastion.ID) == nil {
		t.Fatal("host was removed even though permanent delete was denied")
	}

	// 4. Approving permanent delete removes host and wipes stored credentials.
	callDone = make(chan struct{})
	go func() {
		defer close(callDone)
		text, isErr = mcpCall(t, sockPath, "delete_host", map[string]any{"host": "bastion", "permanent": true})
	}()
	deadline = time.Now().Add(5 * time.Second)
	for a.pendingMCPApproval() == nil {
		p.drain()
		if time.Now().After(deadline) {
			t.Fatal("second permanent delete did not raise UI approval dialog")
		}
		time.Sleep(5 * time.Millisecond)
	}
	tt.Frame()
	if err := tt.Click(locales.McpApproveDeleteAllow()); err != nil {
		t.Fatal(err)
	}
	waitDone(callDone)
	if isErr || !strings.Contains(text, `"permanent": true`) {
		t.Fatalf("approved permanent delete = (%q, err=%v)", text, isErr)
	}
	waitSecretsIdle(t, a, p)
	if a.hosts.Host(bastion.ID) != nil {
		t.Fatal("host still exists after approved permanent delete")
	}
	if _, ok := a.passwords[bastion.ID]; ok {
		t.Fatal("in-memory password still exists after permanent delete")
	}
	if _, ok, _ := p.SecretGet(hostSecretKey(bastion.ID, secretPassword)); ok {
		t.Fatal("credential store password still exists after permanent delete")
	}
}

// TestMCPHostScopeAndRollback verifies MCPHostsSelected isolation (including
// jump-host isolation and auto-allowing newly created hosts) and atomic rollback
// when saving hosts.json fails.
func TestMCPHostScopeAndRollback(t *testing.T) {
	a, _, _, sockPath, runWithUI := startMCPTestHarness(t)

	allowed := &config.Host{ID: "h-allow", Name: "allowed-1", Addr: "10.0.0.1", Port: 22, User: "u1", Auth: config.AuthPassword}
	hidden := &config.Host{ID: "h-secret", Name: "secret-bastion", Addr: "10.0.0.9", Port: 22, User: "root", Auth: config.AuthPassword}
	a.hosts.Add(allowed)
	a.hosts.Add(hidden)

	a.settings.MCPHostMode = config.MCPHostsSelected
	a.settings.MCPAllowedHosts = config.NewNames(allowed.ID)

	var text string
	var isErr bool

	// Disallowed host cannot be read, updated, deleted, or used as jump_host.
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"get_host", map[string]any{"host": "h-secret"}},
		{"update_host", map[string]any{"host": "h-secret", "notes": "pwn"}},
		{"delete_host", map[string]any{"host": "h-secret"}},
		{"create_host", map[string]any{
			"name": "piggyback", "addr": "10.0.0.5", "user": "u",
			"proxy": map[string]any{"kind": "jump", "jump_host": "h-secret"},
		}},
	} {
		runWithUI(func() { text, isErr = mcpCall(t, sockPath, tc.tool, tc.args) })
		if !isErr {
			t.Fatalf("%s on disallowed host should fail, got %q", tc.tool, text)
		}
	}

	// Creating a new host in selected-host mode auto-adds it to MCPAllowedHosts.
	runWithUI(func() {
		text, isErr = mcpCall(t, sockPath, "create_host", map[string]any{
			"name": "agent-created", "addr": "10.0.1.2", "user": "ops", "auth": "agent",
		})
	})
	if isErr {
		t.Fatalf("create_host in selected mode failed: %s", text)
	}
	var created mcp.HostDetail
	_ = json.Unmarshal([]byte(text), &created)
	if !a.settings.MCPAllowedHosts.Has(created.ID) {
		t.Fatalf("expected %s in MCPAllowedHosts, got %q", created.ID, a.settings.MCPAllowedHosts)
	}
	runWithUI(func() { text, isErr = mcpCall(t, sockPath, "get_host", map[string]any{"host": created.ID}) })
	if isErr || !strings.Contains(text, "agent-created") {
		t.Fatalf("get_host on newly created host = (%q, err=%v)", text, isErr)
	}

	// Save failure rolls back create_host (host + newly created folders), update_host, and delete_host.
	a.saveHosts = func(*config.Store) error { return errors.New("disk full") }

	beforeHosts := len(a.hosts.Hosts)
	beforeFolders := len(a.hosts.Folders)
	runWithUI(func() {
		text, isErr = mcpCall(t, sockPath, "create_host", map[string]any{
			"name": "rollback-me", "addr": "10.0.2.1", "user": "ops",
			"folder": "NewGroup / Sub", "create_folder": true,
		})
	})
	if !isErr || !strings.Contains(text, "disk full") {
		t.Fatalf("expected save error, got (%q, err=%v)", text, isErr)
	}
	if len(a.hosts.Hosts) != beforeHosts || len(a.hosts.Folders) != beforeFolders {
		t.Fatalf("create_host did not roll back: hosts=%d/%d folders=%d/%d", len(a.hosts.Hosts), beforeHosts, len(a.hosts.Folders), beforeFolders)
	}

	runWithUI(func() {
		text, isErr = mcpCall(t, sockPath, "update_host", map[string]any{"host": allowed.ID, "notes": "should rollback"})
	})
	if !isErr || allowed.Notes != "" {
		t.Fatalf("update_host did not roll back: notes=%q err=%v (%s)", allowed.Notes, isErr, text)
	}

	runWithUI(func() {
		text, isErr = mcpCall(t, sockPath, "delete_host", map[string]any{"host": allowed.ID})
	})
	if !isErr || allowed.Deleted() {
		t.Fatalf("delete_host did not roll back: deleted=%v err=%v (%s)", allowed.Deleted(), isErr, text)
	}
}

// TestMCPHostValidation checks input validation rules for create_host and update_host.
func TestMCPHostValidation(t *testing.T) {
	a, _, _, sockPath, runWithUI := startMCPTestHarness(t)
	h := &config.Host{ID: "h1", Name: "v1", Addr: "10.0.0.1", Port: 22, User: "root", Auth: config.AuthPassword}
	a.hosts.Add(h)
	f1 := a.hosts.AddFolder("Prod", "")
	a.hosts.AddFolder("DB", f1.ID)
	f2 := a.hosts.AddFolder("Staging", "")
	a.hosts.AddFolder("DB", f2.ID)

	cases := []struct {
		name string
		tool string
		args map[string]any
	}{
		{"invalid port", "create_host", map[string]any{"addr": "1.2.3.4", "user": "u", "port": 70000}},
		{"invalid auth", "create_host", map[string]any{"addr": "1.2.3.4", "user": "u", "auth": "kerberos"}},
		{"key without key_id or key_path", "create_host", map[string]any{"addr": "1.2.3.4", "user": "u", "auth": "key"}},
		{"both key_id and key_path", "create_host", map[string]any{"addr": "1.2.3.4", "user": "u", "auth": "key", "key_id": "k1", "key_path": "~/.ssh/id_ed25519"}},
		{"password on agent auth", "create_host", map[string]any{"addr": "1.2.3.4", "user": "u", "auth": "agent", "password": "x"}},
		{"missing folder without create_folder", "create_host", map[string]any{"addr": "1.2.3.4", "user": "u", "folder": "Missing"}},
		{"ambiguous folder name", "create_host", map[string]any{"addr": "1.2.3.4", "user": "u", "folder": "DB"}},
		{"invalid term_type", "create_host", map[string]any{"addr": "1.2.3.4", "user": "u", "term_type": "bad term!"}},
		{"invalid encoding", "create_host", map[string]any{"addr": "1.2.3.4", "user": "u", "encoding": "ebcdic"}},
		{"duplicate tunnel listener", "create_host", map[string]any{
			"addr": "1.2.3.4", "user": "u",
			"tunnels": []map[string]any{
				{"kind": "local", "listen_port": 8080, "target_host": "127.0.0.1", "target_port": 80},
				{"kind": "dynamic", "listen_port": 8080},
			},
		}},
		{"remote tunnel hostname listen_host", "create_host", map[string]any{
			"addr": "1.2.3.4", "user": "u",
			"tunnels": []map[string]any{
				{"kind": "remote", "listen_host": "example.com", "listen_port": 8080, "target_host": "127.0.0.1", "target_port": 80},
			},
		}},
		{"update port to zero", "update_host", map[string]any{"host": "h1", "port": 0}},
		{"update key_path while auth is password", "update_host", map[string]any{"host": "h1", "key_path": "~/.ssh/id_ed25519"}},
		{"update self jump", "update_host", map[string]any{"host": "h1", "proxy": map[string]any{"kind": "jump", "jump_host": "h1"}}},
		{"proxy password without user", "create_host", map[string]any{
			"addr": "1.2.3.4", "user": "u",
			"proxy": map[string]any{"kind": "socks5", "addr": "127.0.0.1", "password": "secret"},
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var text string
			var isErr bool
			runWithUI(func() { text, isErr = mcpCall(t, sockPath, tc.tool, tc.args) })
			if !isErr {
				t.Fatalf("expected error for %s, got success: %s", tc.name, text)
			}
		})
	}
}
