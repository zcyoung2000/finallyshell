package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"finallyshell/internal/config"
	"finallyshell/internal/icons"
	"finallyshell/internal/mcp"
	"finallyshell/internal/remotefs"
	"finallyshell/internal/sshx"
	"finallyshell/internal/widgets"
	"finallyshell/locales"

	"github.com/egoist/mygo/ui"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

const (
	// mcpIdleTTL is how long an idle background MCP SSH connection stays cached.
	mcpIdleTTL = 5 * time.Minute
	// mcpReapInterval is how often the background pool checks for idle connections.
	mcpReapInterval = 30 * time.Second
)

// mcpApproval represents a pending high-risk command confirmation shown in the UI.
type mcpApproval struct {
	req    mcp.ApprovalRequest
	answer chan bool
}

// mcpPooledConn is a background SSH/SFTP connection opened by MCP for a host
// that did not have an already-connected UI session.
type mcpPooledConn struct {
	client   *ssh.Client
	sftp     *sftp.Client
	lastUsed time.Time
}

func (c *mcpPooledConn) close() {
	if c.sftp != nil {
		_ = c.sftp.Close()
		c.sftp = nil
	}
	if c.client != nil {
		_ = c.client.Close()
		c.client = nil
	}
}

// mcpState holds the app's local IPC MCP server, background SSH pool, audit
// log, pending UI approvals, and Options › MCP page UI state.
type mcpState struct {
	server *mcp.Server
	audit  *mcp.AuditLog
	err    error // non-nil when Start failed

	// ctx is canceled when the server stops or the app closes, unblocking any
	// in-flight UI round trips and stopping the idle reaper.
	ctx    context.Context
	cancel context.CancelFunc

	// UI-thread fields.
	approvals  []*mcpApproval
	hostKeyQ   *sshx.HostKeyQuestion
	copiedAt   time.Time
	copiedWhat string

	// Pool mutex protects background SSH connections across IPC goroutines.
	poolMu sync.Mutex
	pool   map[string]*mcpPooledConn
	reaper bool
}

// mcpBackend adapts *App to mcp.Backend.
type mcpBackend struct{ a *App }

// StartMCP starts the local IPC MCP listener if enabled in settings.
func (a *App) StartMCP() {
	if a.settings.MCPEnabled {
		a.applyMCPSettings()
	}
}

// applyMCPSettings starts or stops the local IPC MCP listener to match
// a.settings.MCPEnabled.
func (a *App) applyMCPSettings() {
	m := &a.mcp
	if m.audit == nil {
		m.audit = mcp.NewAuditLog(func() {
			a.post(func() {})
		})
	}
	if !a.settings.MCPEnabled {
		a.stopMCP()
		return
	}
	if m.server != nil && m.err == nil {
		return
	}
	a.startMCPOnSocket(mcp.DefaultSocketPath(config.Dir()))
}

func (a *App) startMCPOnSocket(sockPath string) {
	m := &a.mcp
	if m.audit == nil {
		m.audit = mcp.NewAuditLog(func() {
			a.post(func() {})
		})
	}
	a.stopMCP()
	m.ctx, m.cancel = context.WithCancel(context.Background())
	sv, err := mcp.Start(sockPath, mcpBackend{a}, m.audit)
	if err != nil {
		m.err = err
		a.redraw()
		return
	}
	m.server = sv
	m.err = nil
	a.startMCPReaper()
	a.redraw()
}

// stopMCP shuts down the local IPC MCP listener, rejects pending approval
// prompts, and closes pooled background SSH connections.
func (a *App) stopMCP() {
	m := &a.mcp
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	if m.server != nil {
		_ = m.server.Close()
		m.server = nil
	}
	m.err = nil
	for _, ap := range m.approvals {
		select {
		case ap.answer <- false:
		default:
		}
	}
	m.approvals = nil
	if m.hostKeyQ != nil {
		select {
		case m.hostKeyQ.Answer <- false:
		default:
		}
		m.hostKeyQ = nil
	}
	a.closeMCPPool()
	a.redraw()
}

func (a *App) startMCPReaper() {
	m := &a.mcp
	m.poolMu.Lock()
	if m.reaper {
		m.poolMu.Unlock()
		return
	}
	ctx := m.ctx
	m.reaper = true
	m.poolMu.Unlock()

	go func() {
		ticker := time.NewTicker(mcpReapInterval)
		defer func() {
			ticker.Stop()
			m.poolMu.Lock()
			m.reaper = false
			m.poolMu.Unlock()
		}()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				a.reapMCPPool()
			}
		}
	}()
}

func (a *App) reapMCPPool() {
	m := &a.mcp
	now := time.Now()
	var stale []*mcpPooledConn
	m.poolMu.Lock()
	for id, pc := range m.pool {
		if now.Sub(pc.lastUsed) > mcpIdleTTL {
			stale = append(stale, pc)
			delete(m.pool, id)
		}
	}
	m.poolMu.Unlock()
	for _, pc := range stale {
		pc.close()
	}
	if len(stale) > 0 {
		a.post(func() {})
	}
}

func (a *App) closeMCPPool() {
	m := &a.mcp
	m.poolMu.Lock()
	conns := make([]*mcpPooledConn, 0, len(m.pool))
	for id, pc := range m.pool {
		conns = append(conns, pc)
		delete(m.pool, id)
	}
	m.poolMu.Unlock()
	for _, pc := range conns {
		pc.close()
	}
}

func (a *App) mcpPoolCount() int {
	m := &a.mcp
	m.poolMu.Lock()
	defer m.poolMu.Unlock()
	return len(m.pool)
}

func mcpExecutablePath() string {
	exe, err := os.Executable()
	if err == nil && exe != "" {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
			exe = resolved
		}
		// Avoid showing Go test binaries in preview screenshots or test runs.
		if !strings.HasSuffix(exe, ".test") && !strings.HasSuffix(exe, ".test.exe") {
			return exe
		}
	}
	if runtime.GOOS == "darwin" {
		return "/Applications/Finallyshell.app/Contents/MacOS/Finallyshell"
	}
	return "Finallyshell"
}

// callUI runs fn on the UI thread and waits for it to finish, or returns early
// if ctx or the MCP server context is canceled.
func (a *App) callUI(ctx context.Context, fn func()) error {
	done := make(chan struct{})
	srvCtx := a.mcp.ctx
	a.post(func() {
		fn()
		close(done)
	})
	if srvCtx == nil {
		select {
		case <-done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-srvCtx.Done():
		return errors.New("MCP server stopped")
	}
}

// folderPathLabel returns "Prod / DB" for a folder ID, or "" for root.
func (a *App) folderPathLabel(folderID string) string {
	if folderID == "" {
		return ""
	}
	chain := a.hosts.FolderPath(folderID)
	if len(chain) == 0 {
		return ""
	}
	parts := make([]string, len(chain))
	for i, f := range chain {
		parts[i] = f.Name
	}
	return strings.Join(parts, " / ")
}

func (a *App) hostConnectedInUI(hostID string) bool {
	for _, s := range a.everySession() {
		if s.Host != nil && s.Host.ID == hostID && s.status == statusConnected && s.client != nil {
			return true
		}
	}
	return false
}

func (a *App) hostInfoOf(h *config.Host) mcp.HostInfo {
	p := config.ProxyOf(h)
	hasJump := p != nil && p.Kind == config.ProxyJump
	hasProxy := p != nil && p.Kind != config.ProxyJump
	execPolicy := "enabled"
	if !h.MonitorEnabled() {
		execPolicy = "no_monitor"
	}
	info := mcp.HostInfo{
		ID:         h.ID,
		Name:       h.Title(),
		Folder:     a.folderPathLabel(h.Folder),
		Addr:       h.Addr,
		Port:       h.PortOr22(),
		User:       h.User,
		Auth:       string(h.Auth),
		Notes:      strings.TrimSpace(h.Notes),
		Connected:  a.hostConnectedInUI(h.ID),
		HasJump:    hasJump,
		HasProxy:   hasProxy,
		ExecPolicy: execPolicy,
		Deleted:    h.Deleted(),
	}
	if h.Deleted() {
		info.DeletedAt = h.DeletedAt.UTC().Format(time.RFC3339)
	}
	return info
}

// --- mcp.Backend implementation ---

func (b mcpBackend) ServerVersion() string { return "0.6.0" }

func (b mcpBackend) ListHosts(ctx context.Context, query, folder string, includeDeleted bool) ([]mcp.HostInfo, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	fq := strings.ToLower(strings.TrimSpace(folder))
	var out []mcp.HostInfo
	err := b.a.callUI(ctx, func() {
		candidates := b.a.hosts.Live()
		if includeDeleted {
			candidates = append(candidates, b.a.hosts.Deleted()...)
		}
		out = make([]mcp.HostInfo, 0, len(candidates))
		for _, h := range candidates {
			if !b.a.settings.MCPHostAllowed(h.ID) {
				continue
			}
			info := b.a.hostInfoOf(h)
			if fq != "" && !strings.Contains(strings.ToLower(info.Folder), fq) {
				continue
			}
			if q != "" {
				hay := strings.ToLower(strings.Join([]string{info.ID, info.Name, info.Addr, info.User, info.Notes, info.Folder}, "\n"))
				if !strings.Contains(hay, q) {
					continue
				}
			}
			out = append(out, info)
		}
	})
	return out, err
}

func (b mcpBackend) ListSessions(ctx context.Context) ([]mcp.SessionInfo, error) {
	var out []mcp.SessionInfo
	err := b.a.callUI(ctx, func() {
		for _, s := range b.a.everySession() {
			if s.isNewTab() || s.isPanelTab() || s.isLocal() || s.Host == nil {
				continue
			}
			if !b.a.settings.MCPHostAllowed(s.Host.ID) {
				continue
			}
			status := "closed"
			switch s.status {
			case statusConnected:
				status = "connected"
			case statusConnecting:
				status = "connecting"
			case statusFailed:
				status = "failed"
			}
			cwd := s.files.cwd
			if p := s.pane(); p != nil && p.shell.dir != "" {
				cwd = p.shell.dir
			}
			out = append(out, mcp.SessionInfo{
				SessionID: s.ID,
				HostID:    s.Host.ID,
				Name:      s.label(),
				Target:    s.Host.Target(),
				Status:    status,
				Connected: s.status == statusConnected && s.client != nil,
				Cwd:       cwd,
			})
		}
	})
	return out, err
}

func (b mcpBackend) ResolveHost(ctx context.Context, hostRef string) (mcp.HostInfo, error) {
	ref := strings.TrimSpace(hostRef)
	var info mcp.HostInfo
	var resolveErr error
	if err := b.a.callUI(ctx, func() {
		h, err := b.a.findMCPHost(ref)
		if err != nil {
			resolveErr = err
			return
		}
		info = b.a.hostInfoOf(h)
	}); err != nil {
		return mcp.HostInfo{}, err
	}
	return info, resolveErr
}

// findMCPHost resolves ref (ID or name) among allowed live hosts on the UI thread.
func (a *App) findMCPHost(ref string) (*config.Host, error) {
	if ref == "" {
		return nil, errors.New("host is required")
	}
	live := a.hosts.Live()
	// 1. Exact ID match.
	for _, h := range live {
		if h.ID == ref {
			if !a.settings.MCPHostAllowed(h.ID) {
				return nil, fmt.Errorf("host %q (%s) is not enabled for MCP access in Options › MCP", h.Title(), h.ID)
			}
			return h, nil
		}
	}
	// 2. Exact title/name match (case-sensitive, then case-insensitive).
	var exact, ci []*config.Host
	lower := strings.ToLower(ref)
	for _, h := range live {
		if !a.settings.MCPHostAllowed(h.ID) {
			continue
		}
		if h.Title() == ref || h.Name == ref {
			exact = append(exact, h)
		} else if strings.ToLower(h.Title()) == lower || strings.ToLower(h.Name) == lower {
			ci = append(ci, h)
		}
	}
	matches := exact
	if len(matches) == 0 {
		matches = ci
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return nil, fmt.Errorf("host %q not found among MCP-accessible hosts (call list_hosts first)", ref)
	default:
		ids := make([]string, len(matches))
		for i, h := range matches {
			ids[i] = fmt.Sprintf("%s (%s)", h.ID, h.Addr)
		}
		return nil, fmt.Errorf("ambiguous host name %q; specify host ID instead: %s", ref, strings.Join(ids, ", "))
	}
}

func (b mcpBackend) ApproveDangerous(ctx context.Context, req mcp.ApprovalRequest) (bool, error) {
	ap := &mcpApproval{
		req:    req,
		answer: make(chan bool, 1),
	}
	if err := b.a.callUI(ctx, func() {
		b.a.mcp.approvals = append(b.a.mcp.approvals, ap)
		b.a.plat.FocusWindow(WindowMain)
	}); err != nil {
		return false, err
	}

	cleanup := func() {
		b.a.post(func() {
			b.a.mcp.approvals = slices.DeleteFunc(b.a.mcp.approvals, func(x *mcpApproval) bool { return x == ap })
		})
	}

	srvCtx := b.a.mcp.ctx
	if srvCtx == nil {
		select {
		case ok := <-ap.answer:
			return ok, nil
		case <-ctx.Done():
			cleanup()
			return false, ctx.Err()
		}
	}
	select {
	case ok := <-ap.answer:
		return ok, nil
	case <-ctx.Done():
		cleanup()
		return false, ctx.Err()
	case <-srvCtx.Done():
		cleanup()
		return false, errors.New("MCP server stopped")
	}
}

// mcpDialPlan carries everything prepared on the UI thread to dial a host on a
// background worker goroutine.
type mcpDialPlan struct {
	host       config.Host
	opts       sshx.Options
	loadKeys   func(ctx context.Context) (keySecrets, error)
	passphrase func(ctx context.Context) string
}

// acquireSSHClient returns an active UI session's *ssh.Client if connected,
// otherwise returns (or dials) a pooled background *ssh.Client.
func (a *App) acquireSSHClient(ctx context.Context, hostID string) (client *ssh.Client, sftpClient *sftp.Client, pooled bool, err error) {
	// 1. Check active UI sessions first (zero handshake latency).
	var uiClient *ssh.Client
	var uiSFTP *sftp.Client
	var allowed bool
	if err := a.callUI(ctx, func() {
		allowed = a.settings.MCPHostAllowed(hostID)
		if !allowed {
			return
		}
		for _, s := range a.everySession() {
			if s.Host != nil && s.Host.ID == hostID && s.status == statusConnected && s.client != nil {
				uiClient = s.client
				uiSFTP = s.sftp
				return
			}
		}
	}); err != nil {
		return nil, nil, false, err
	}
	if !allowed {
		return nil, nil, false, fmt.Errorf("host %q is not enabled for MCP access", hostID)
	}
	if uiClient != nil {
		return uiClient, uiSFTP, false, nil
	}

	// 2. Check background MCP pool.
	a.mcp.poolMu.Lock()
	if pc := a.mcp.pool[hostID]; pc != nil && pc.client != nil {
		pc.lastUsed = time.Now()
		c, sc := pc.client, pc.sftp
		a.mcp.poolMu.Unlock()
		return c, sc, true, nil
	}
	a.mcp.poolMu.Unlock()

	// 3. Prepare credentials (loading unread Keychain entries cleanly via secret queue).
	plan, err := a.prepareMCPDial(ctx, hostID)
	if err != nil {
		return nil, nil, false, err
	}
	if plan.passphrase != nil {
		plan.opts.Passphrase = plan.passphrase(ctx)
	}
	var keys keySecrets
	if plan.loadKeys != nil {
		if keys, err = plan.loadKeys(ctx); err != nil {
			return nil, nil, false, err
		}
		keys.fill(&plan.host, &plan.opts)
	}
	dialed, err := sshx.Dial(&plan.host, plan.opts)
	keys.wipe()
	if err != nil {
		return nil, nil, false, fmt.Errorf("connect to %s: %w", plan.host.Title(), err)
	}

	// Save into background pool (closing any superseded connection).
	a.mcp.poolMu.Lock()
	if a.mcp.pool == nil {
		a.mcp.pool = map[string]*mcpPooledConn{}
	}
	if old := a.mcp.pool[hostID]; old != nil {
		go old.close()
	}
	a.mcp.pool[hostID] = &mcpPooledConn{client: dialed, lastUsed: time.Now()}
	a.mcp.poolMu.Unlock()
	a.post(func() {})
	return dialed, nil, true, nil
}

func (a *App) dropPooledClient(hostID string, bad *ssh.Client) {
	a.mcp.poolMu.Lock()
	pc := a.mcp.pool[hostID]
	if pc != nil && pc.client == bad {
		delete(a.mcp.pool, hostID)
	} else {
		pc = nil
	}
	a.mcp.poolMu.Unlock()
	if pc != nil {
		pc.close()
		a.post(func() {})
	}
}

func (a *App) prepareMCPDial(ctx context.Context, hostID string) (mcpDialPlan, error) {
	// Step A: trigger any unread Keychain secrets for host + jump/proxy chain.
	secretsReady := make(chan struct{}, 1)
	var found bool
	var waiting bool
	if err := a.callUI(ctx, func() {
		h := a.hosts.Host(hostID)
		if h == nil || h.Deleted() || !a.settings.MCPHostAllowed(hostID) {
			return
		}
		found = true
		waiting = a.readChainSecrets(h, func() {
			select {
			case secretsReady <- struct{}{}:
			default:
			}
		})
	}); err != nil {
		return mcpDialPlan{}, err
	}
	if !found {
		return mcpDialPlan{}, fmt.Errorf("host %q not found or not enabled for MCP access", hostID)
	}
	if waiting {
		select {
		case <-secretsReady:
		case <-ctx.Done():
			return mcpDialPlan{}, ctx.Err()
		}
	}

	// Step B: build sshx.Options and key loaders on UI thread.
	var plan mcpDialPlan
	var buildErr error
	askHostKey := func(q *sshx.HostKeyQuestion) {
		a.post(func() {
			a.mcp.hostKeyQ = q
			a.plat.FocusWindow(WindowMain)
		})
	}
	if err := a.callUI(ctx, func() {
		h := a.hosts.Host(hostID)
		if h == nil || h.Deleted() || !a.settings.MCPHostAllowed(hostID) {
			buildErr = fmt.Errorf("host %q not found or not enabled for MCP access", hostID)
			return
		}
		if need := a.missingSecret(h); need != nil {
			buildErr = fmt.Errorf("password required for %s (%s): connect once in Finallyshell or enable Remember password", h.Title(), need.who)
			return
		}
		opts, err := a.dialOptions(h, a.passwords[h.ID], askHostKey)
		if err != nil {
			buildErr = err
			return
		}
		opts.KeepAlive = a.keepAlive()
		loadKeys, err := a.keyLoader(h)
		if err != nil {
			buildErr = err
			return
		}
		plan = mcpDialPlan{
			host:       *h,
			opts:       opts,
			loadKeys:   loadKeys,
			passphrase: a.storedPassphrase(h),
		}
	}); err != nil {
		return mcpDialPlan{}, err
	}
	return plan, buildErr
}

// acquireSFTPClient returns an SFTP client for hostID and whether the caller
// owns it and must close it after the call.
func (a *App) acquireSFTPClient(ctx context.Context, hostID string) (sc *sftp.Client, shouldClose bool, err error) {
	client, existingSC, pooled, err := a.acquireSSHClient(ctx, hostID)
	if err != nil {
		return nil, false, err
	}
	if existingSC != nil {
		return existingSC, false, nil
	}
	newSC, err := remotefs.NewClient(client)
	if err != nil && pooled {
		// Stale pooled SSH connection: evict and redial once.
		a.dropPooledClient(hostID, client)
		client, existingSC, pooled, err = a.acquireSSHClient(ctx, hostID)
		if err != nil {
			return nil, false, err
		}
		if existingSC != nil {
			return existingSC, false, nil
		}
		newSC, err = remotefs.NewClient(client)
	}
	if err != nil {
		return nil, false, fmt.Errorf("open SFTP channel: %w", err)
	}
	if pooled {
		a.mcp.poolMu.Lock()
		if pc := a.mcp.pool[hostID]; pc != nil && pc.client == client {
			if pc.sftp != nil {
				_ = newSC.Close()
				newSC = pc.sftp
			} else {
				pc.sftp = newSC
			}
			pc.lastUsed = time.Now()
		}
		a.mcp.poolMu.Unlock()
		return newSC, false, nil
	}
	// Opened transiently on an existing UI SSH client without an SFTP client.
	return newSC, true, nil
}

func (b mcpBackend) Exec(ctx context.Context, hostID, command, cwd string, timeout time.Duration) (mcp.ExecResult, error) {
	client, _, pooled, err := b.a.acquireSSHClient(ctx, hostID)
	if err != nil {
		return mcp.ExecResult{}, err
	}
	res, err := mcp.ExecCommand(ctx, client, command, cwd, timeout, mcp.DefaultMaxOutputBytes)
	if err != nil && pooled && ctx.Err() == nil && isTransportErr(err) {
		// Pooled connection dropped while idle: evict and retry once.
		b.a.dropPooledClient(hostID, client)
		client, _, _, err = b.a.acquireSSHClient(ctx, hostID)
		if err != nil {
			return mcp.ExecResult{}, err
		}
		res, err = mcp.ExecCommand(ctx, client, command, cwd, timeout, mcp.DefaultMaxOutputBytes)
	}
	return res, err
}

func (b mcpBackend) SFTPList(ctx context.Context, hostID, dirPath string) (mcp.SFTPListResult, error) {
	sc, shouldClose, err := b.a.acquireSFTPClient(ctx, hostID)
	if err != nil {
		return mcp.SFTPListResult{}, err
	}
	if shouldClose {
		defer sc.Close()
	}
	return mcp.SFTPList(ctx, sc, dirPath)
}

func (b mcpBackend) SFTPRead(ctx context.Context, hostID, filePath string, startLine, maxLines int) (mcp.SFTPReadResult, error) {
	sc, shouldClose, err := b.a.acquireSFTPClient(ctx, hostID)
	if err != nil {
		return mcp.SFTPReadResult{}, err
	}
	if shouldClose {
		defer sc.Close()
	}
	return mcp.SFTPRead(ctx, sc, filePath, startLine, maxLines, mcp.DefaultMaxReadBytes)
}

func isTransportErr(err error) bool {
	if err == nil {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "eof") || strings.Contains(msg, "closed") || strings.Contains(msg, "broken pipe") || strings.Contains(msg, "reset by peer")
}

// --- UI Approval & Host Key Dialogs ---

func (a *App) pendingMCPApproval() *mcpApproval {
	if len(a.mcp.approvals) == 0 {
		return nil
	}
	return a.mcp.approvals[0]
}

func (a *App) resolveMCPApproval(ap *mcpApproval, allow bool) {
	a.mcp.approvals = slices.DeleteFunc(a.mcp.approvals, func(x *mcpApproval) bool { return x == ap })
	select {
	case ap.answer <- allow:
	default:
	}
}

func (a *App) mcpDialogs(c *ui.Context) {
	if ap := a.pendingMCPApproval(); ap != nil {
		open := true
		ui.Modal(c, &open, func() { a.mcpApprovalView(c, ap) })
		if !open {
			a.resolveMCPApproval(ap, false)
		}
	}
	if q := a.mcp.hostKeyQ; q != nil {
		open := true
		ui.Modal(c, &open, func() { a.mcpHostKeyView(c, q) })
		if !open && a.mcp.hostKeyQ == q {
			q.Answer <- false
			a.mcp.hostKeyQ = nil
		}
	}
}

func (a *App) mcpApprovalView(c *ui.Context, ap *mcpApproval) {
	req := ap.req
	title := locales.McpApproveTitle()
	body := locales.McpApproveBody()
	allowLabel := locales.McpApproveAllow()
	if req.Match.Rule == mcp.DangerRuleDeleteHostPermanent {
		title = locales.McpApproveDeleteTitle()
		body = locales.McpApproveDeleteBody()
		allowLabel = locales.McpApproveDeleteAllow()
	}
	ui.Column(c).Width(500).Gap(12).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, icons.Get("triangle-alert")).FontSize(18).TextColor(theme.Warning).Shrink(0)
			ui.Text(c, title).FontSize(16).FontWeight(600).LetterSpacing(-0.25).Grow(1)
		})
		widgets.Muted(c, body)
		ui.Column(c).Gap(6).Padding(10, 12).Radius(8).Background(colors.note).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				widgets.Muted(c, locales.McpApproveHost()).FontSize(12).Width(68).Shrink(0)
				ui.Text(c, req.HostName+" · "+req.Target).FontSize(12.5).FontWeight(600).FontFeatures("tnum").SingleLine().Grow(1).MinWidth(0)
			})
			ui.Row(c).Gap(8).AlignItems(ui.Start).Children(func() {
				widgets.Muted(c, locales.McpApproveRisk()).FontSize(12).Width(68).Shrink(0)
				ui.Text(c, req.Match.Reason).FontSize(12).FontWeight(500).TextColor(theme.Warning).Grow(1).MinWidth(0)
			})
			if req.Cwd != "" {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					widgets.Muted(c, locales.McpApproveCwd()).FontSize(12).Width(68).Shrink(0)
					ui.Text(c, req.Cwd).Font("monospace").FontSize(12).SingleLine().Grow(1).MinWidth(0)
				})
			}
		})
		ui.Scroll(c).MaxHeight(140).Padding(10, 12).Radius(8).Background(theme.Surface).Border(1, colors.line).Children(func() {
			ui.Text(c, req.Command).Font("monospace").FontSize(12.5).Selectable()
		})
		ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
			if ui.Button(c, locales.McpApproveDeny()).AutoFocus().Clicked() {
				a.resolveMCPApproval(ap, false)
			}
			allowBtn := ui.ButtonBase(c).Padding(theme.Space(1.5), theme.Space(3.5)).Radius(theme.Radius).
				Background(theme.Danger).TextColor(theme.AccentText).Label(allowLabel)
			if allowBtn.Pressed() {
				allowBtn.Background(theme.Danger.Alpha(0.82))
			} else if allowBtn.Hovered() {
				allowBtn.Background(theme.Danger.Alpha(0.90))
			}
			allowBtn.Children(func() {
				ui.Text(c, allowLabel).FontWeight(600).SingleLine()
			})
			if allowBtn.Clicked() {
				a.resolveMCPApproval(ap, true)
			}
		})
	})
}

func (a *App) mcpHostKeyView(c *ui.Context, q *sshx.HostKeyQuestion) {
	ui.Column(c).Width(460).Gap(10).Children(func() {
		ui.Text(c, locales.HostKeyTitle()).FontSize(16).FontWeight(600).LetterSpacing(-0.25)
		ui.Text(c, locales.HostKeyBody(q.Host))
		ui.Column(c).Gap(4).Padding(10, 12).Radius(8).Background(colors.note).Children(func() {
			widgets.Muted(c, q.KeyType)
			ui.Text(c, q.Fingerprint).Font("monospace").Selectable()
		})
		ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
			if ui.Button(c, locales.Reject()).Clicked() {
				q.Answer <- false
				a.mcp.hostKeyQ = nil
			}
			if ui.PrimaryButton(c, locales.TrustAndConnect()).Clicked() {
				q.Answer <- true
				a.mcp.hostKeyQ = nil
			}
		})
	})
}
