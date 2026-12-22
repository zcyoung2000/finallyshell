package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"

	"finallyshell/internal/config"
	"finallyshell/internal/mcp"
)

func (a *App) evictPooledHost(hostID string) {
	a.mcp.poolMu.Lock()
	pc := a.mcp.pool[hostID]
	delete(a.mcp.pool, hostID)
	a.mcp.poolMu.Unlock()
	if pc != nil {
		go pc.close()
	}
}

func (a *App) hostDetailOf(h *config.Host) mcp.HostDetail {
	detail := mcp.HostDetail{
		HostInfo:         a.hostInfoOf(h),
		FolderID:         a.folderOf(h),
		RememberPassword: h.RemembersPassword(),
		Monitor:          h.MonitorEnabled(),
		TermType:         h.TermTypeOrDefault(),
		Encoding:         string(h.Encoding),
		Backspace:        string(h.Backspace),
		Delete:           string(h.Delete),
	}
	if h.Auth == config.AuthKey {
		if h.UsesManagedKey() {
			detail.KeyID = h.KeyID
			detail.KeyFingerprint = h.KeyFingerprint
			if k := a.keys.Resolve(h); k != nil {
				detail.KeyName = k.Name
				detail.KeyFingerprint = k.Fingerprint
			}
		} else {
			detail.KeyPath = h.KeyPath
		}
	}
	if p := config.ProxyOf(h); p != nil {
		pi := &mcp.ProxyInfo{Kind: string(p.Kind)}
		if p.Kind == config.ProxyJump {
			pi.JumpHostID = p.JumpHost
			if j := a.hosts.Host(p.JumpHost); j != nil && !j.Deleted() && a.settings.MCPHostAllowed(j.ID) {
				pi.JumpHostName = j.Title()
			}
		} else {
			pi.Addr = p.Addr
			pi.Port = p.PortOrDefault()
			pi.User = p.User
		}
		detail.Proxy = pi
	}
	if len(h.Tunnels) > 0 {
		detail.Tunnels = make([]mcp.TunnelInfo, len(h.Tunnels))
		for i, t := range h.Tunnels {
			detail.Tunnels[i] = mcp.TunnelInfo{
				Kind:       string(t.Kind),
				ListenHost: t.ListenHostOrLoopback(),
				ListenPort: t.ListenPort,
				TargetHost: t.TargetHost,
				TargetPort: t.TargetPort,
				Enabled:    t.Enabled(),
			}
		}
	}
	if users := a.mcpJumpDependents(h); len(users) > 0 {
		detail.JumpDependents = users
	}
	if !h.CreatedAt.IsZero() {
		detail.CreatedAt = h.CreatedAt.UTC().Format(time.RFC3339)
	}
	if !h.LastConnectedAt.IsZero() {
		detail.LastConnectedAt = h.LastConnectedAt.UTC().Format(time.RFC3339)
	}
	return detail
}

// mcpJumpDependents returns MCP-accessible live hosts that use h as their jump host.
func (a *App) mcpJumpDependents(h *config.Host) []string {
	var out []string
	for _, u := range a.jumpUsers(h) {
		if !a.settings.MCPHostAllowed(u.ID) {
			continue
		}
		out = append(out, fmt.Sprintf("%s (%s)", u.Title(), u.ID))
	}
	return out
}

func (a *App) findMCPHostByName(ref string, candidates []*config.Host) (*config.Host, error) {
	var exact, ci []*config.Host
	lower := strings.ToLower(ref)
	for _, h := range candidates {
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
		return nil, nil
	default:
		ids := make([]string, len(matches))
		for i, h := range matches {
			ids[i] = fmt.Sprintf("%s (%s)", h.ID, h.Addr)
		}
		return nil, fmt.Errorf("ambiguous host name %q; specify host ID instead: %s", ref, strings.Join(ids, ", "))
	}
}

func (a *App) findMCPHostAny(ref string, includeDeleted bool) (*config.Host, error) {
	if !includeDeleted {
		return a.findMCPHost(ref)
	}
	if ref == "" {
		return nil, errors.New("host is required")
	}
	if h := a.hosts.Host(ref); h != nil {
		if !a.settings.MCPHostAllowed(h.ID) {
			return nil, fmt.Errorf("host %q (%s) is not enabled for MCP access in Options › MCP", h.Title(), h.ID)
		}
		return h, nil
	}
	h, err := a.findMCPHostByName(ref, a.hosts.Live())
	if err != nil || h != nil {
		return h, err
	}
	h, err = a.findMCPHostByName(ref, a.hosts.Deleted())
	if err != nil || h != nil {
		return h, err
	}
	return nil, fmt.Errorf("host %q not found among MCP-accessible hosts (call list_hosts first)", ref)
}

func (a *App) findMCPDeletedHost(ref string) (*config.Host, error) {
	if ref == "" {
		return nil, errors.New("host is required")
	}
	if h := a.hosts.Host(ref); h != nil {
		if !a.settings.MCPHostAllowed(h.ID) {
			return nil, fmt.Errorf("host %q (%s) is not enabled for MCP access in Options › MCP", h.Title(), h.ID)
		}
		if !h.Deleted() {
			return nil, fmt.Errorf("host %q (%s) is not deleted", h.Title(), h.ID)
		}
		return h, nil
	}
	h, err := a.findMCPHostByName(ref, a.hosts.Deleted())
	if err != nil {
		return nil, err
	}
	if h != nil {
		return h, nil
	}
	return nil, fmt.Errorf("deleted host %q not found (call list_hosts with include_deleted=true)", ref)
}

func (a *App) findMCPKey(ref string) (*config.SSHKey, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, errors.New("key_id is required")
	}
	if k := a.keys.Key(ref); k != nil {
		return k, nil
	}
	var matches []*config.SSHKey
	for _, k := range a.keys.Sorted() {
		if strings.EqualFold(k.Name, ref) {
			matches = append(matches, k)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return nil, fmt.Errorf("managed key %q not found (call list_keys to see available keys)", ref)
	default:
		ids := make([]string, len(matches))
		for i, k := range matches {
			ids[i] = fmt.Sprintf("%s (%s)", k.ID, k.Name)
		}
		return nil, fmt.Errorf("ambiguous key name %q; specify key ID instead: %s", ref, strings.Join(ids, ", "))
	}
}

func (a *App) addUniqueFolder(name, parent string) *config.Folder {
	f := a.hosts.AddFolder(name, parent)
	// Ensure uniqueness when multiple folders are created within the same nanosecond.
	for slices.ContainsFunc(a.hosts.Folders, func(other *config.Folder) bool { return other != f && other.ID == f.ID }) {
		f.ID += "-"
	}
	return f
}

func (a *App) openCreatedFolders(created []*config.Folder) {
	if !a.manager.opened {
		return
	}
	for _, f := range created {
		a.manager.tree.Open.Add(managerItem{folder: f.ID})
	}
}

func (a *App) rollbackFolders(created []*config.Folder) {
	if len(created) == 0 {
		return
	}
	a.hosts.Folders = slices.DeleteFunc(a.hosts.Folders, func(f *config.Folder) bool {
		return slices.Contains(created, f)
	})
}

func (a *App) resolveOrCreateMCPFolder(ref string, create bool) (string, []*config.Folder, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", nil, nil
	}
	if f := a.hosts.Folder(ref); f != nil {
		return f.ID, nil, nil
	}
	rawParts := strings.Split(ref, "/")
	parts := make([]string, len(rawParts))
	for i, p := range rawParts {
		p = strings.TrimSpace(p)
		if p == "" {
			return "", nil, fmt.Errorf("invalid folder path %q: empty segment", ref)
		}
		parts[i] = p
	}

	// 1. Match full path from top level.
	parent := ""
	matched := 0
	for _, seg := range parts {
		var found *config.Folder
		for _, sub := range a.hosts.Subfolders(parent) {
			if strings.EqualFold(sub.Name, seg) {
				found = sub
				break
			}
		}
		if found == nil {
			break
		}
		parent = found.ID
		matched++
	}
	if matched == len(parts) {
		return parent, nil, nil
	}

	// 2. For a single segment, also match a unique folder name anywhere in the tree.
	if len(parts) == 1 {
		var matches []*config.Folder
		for _, f := range a.allFolders() {
			if strings.EqualFold(f.Name, parts[0]) {
				matches = append(matches, f)
			}
		}
		switch len(matches) {
		case 1:
			return matches[0].ID, nil, nil
		case 0:
		default:
			labels := make([]string, len(matches))
			for i, f := range matches {
				labels[i] = fmt.Sprintf("%s (%s)", a.folderPathLabel(f.ID), f.ID)
			}
			return "", nil, fmt.Errorf("ambiguous folder name %q; specify full path or folder ID: %s", ref, strings.Join(labels, ", "))
		}
	}

	if !create {
		return "", nil, fmt.Errorf("folder %q not found (call list_folders to see existing folders, or set create_folder=true)", ref)
	}

	var created []*config.Folder
	for _, seg := range parts[matched:] {
		f := a.addUniqueFolder(seg, parent)
		created = append(created, f)
		parent = f.ID
	}
	return parent, created, nil
}

func parseEncoding(s string) (config.Encoding, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return config.EncodingDefault, nil
	}
	for _, enc := range config.Encodings {
		if string(enc) == s {
			return enc, nil
		}
	}
	allowed := make([]string, len(config.Encodings))
	for i, enc := range config.Encodings {
		allowed[i] = string(enc)
	}
	return "", fmt.Errorf("invalid encoding %q (valid: %s)", s, strings.Join(allowed, ", "))
}

func parseBackspace(s string) (config.BackspaceKey, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	switch config.BackspaceKey(s) {
	case config.BackspaceDefault, config.BackspaceDEL, config.BackspaceCtrlH:
		return config.BackspaceKey(s), nil
	default:
		return "", fmt.Errorf("invalid backspace %q (valid: \"\", \"del\", \"ctrl-h\")", s)
	}
}

func parseDeleteKey(s string) (config.DeleteKey, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	switch config.DeleteKey(s) {
	case config.DeleteDefault, config.DeleteVT220, config.DeleteDEL, config.DeleteCtrlH:
		return config.DeleteKey(s), nil
	default:
		return "", fmt.Errorf("invalid delete %q (valid: \"\", \"vt220\", \"del\", \"ctrl-h\")", s)
	}
}

func parseTermType(s string) (string, error) {
	s = strings.TrimSpace(s)
	if !validTermType(s) {
		return "", fmt.Errorf("invalid term_type %q", s)
	}
	if s == config.DefaultTermType {
		return "", nil
	}
	return s, nil
}

func (a *App) parseProxyInput(cand *config.Host, in *mcp.ProxyInput) (*config.ProxyConfig, error) {
	if in == nil {
		return nil, nil
	}
	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	switch kind {
	case "", "none":
		return nil, nil
	case string(config.ProxySOCKS5), string(config.ProxyHTTP):
		pk := config.ProxyKind(kind)
		addr := strings.TrimSpace(in.Addr)
		if addr == "" {
			return nil, fmt.Errorf("proxy.addr is required for %s proxy", kind)
		}
		port := in.Port
		if port == 0 {
			port = config.DefaultProxyPort(pk)
		}
		if port < 1 || port > 65535 {
			return nil, fmt.Errorf("invalid proxy.port %d (must be 1-65535)", port)
		}
		user := strings.TrimSpace(in.User)
		if user == "" && in.Password != nil && *in.Password != "" {
			return nil, errors.New("proxy.password requires proxy.user")
		}
		return &config.ProxyConfig{
			Kind: pk,
			Addr: addr,
			Port: port,
			User: user,
		}, nil
	case string(config.ProxyJump):
		jumpRef := strings.TrimSpace(in.JumpHost)
		if jumpRef == "" {
			return nil, errors.New("proxy.jump_host is required when proxy.kind is \"jump\"")
		}
		jump, err := a.findMCPHost(jumpRef)
		if err != nil {
			return nil, fmt.Errorf("invalid proxy.jump_host: %w", err)
		}
		if cand.ID != "" && jump.ID == cand.ID {
			return nil, errors.New("a host cannot use itself as its jump host")
		}
		p := &config.ProxyConfig{
			Kind:     config.ProxyJump,
			JumpHost: jump.ID,
		}
		check := cand.Clone()
		check.Proxy = p
		if _, err := a.hosts.JumpHosts(check); err != nil {
			return nil, fmt.Errorf("invalid jump host chain: %w", err)
		}
		return p, nil
	default:
		return nil, fmt.Errorf("invalid proxy.kind %q (valid: \"none\", \"socks5\", \"http\", \"jump\")", in.Kind)
	}
}

func parseTunnelsInput(inputs []mcp.TunnelInput) ([]config.Tunnel, error) {
	if len(inputs) == 0 {
		return nil, nil
	}
	out := make([]config.Tunnel, 0, len(inputs))
	for i, in := range inputs {
		kind := config.TunnelKind(strings.ToLower(strings.TrimSpace(in.Kind)))
		switch kind {
		case config.TunnelLocal, config.TunnelRemote, config.TunnelDynamic:
		default:
			return nil, fmt.Errorf("tunnel[%d]: invalid kind %q (valid: local, remote, dynamic)", i, in.Kind)
		}
		if in.ListenPort < 1 || in.ListenPort > 65535 {
			return nil, fmt.Errorf("tunnel[%d]: invalid listen_port %d (must be 1-65535)", i, in.ListenPort)
		}
		listenHost := strings.TrimSpace(in.ListenHost)
		if listenHost != "" {
			if config.IsLoopback(listenHost) {
				if (remoteSide(kind) && strings.EqualFold(listenHost, "localhost")) || listenHost == config.LoopbackHost {
					listenHost = ""
				}
			} else {
				if !validHost(listenHost) {
					return nil, fmt.Errorf("tunnel[%d]: invalid listen_host %q", i, listenHost)
				}
				if remoteSide(kind) && net.ParseIP(listenHost) == nil {
					return nil, fmt.Errorf("tunnel[%d]: remote listen_host %q must be empty, localhost, or an IP address", i, listenHost)
				}
			}
		}
		t := config.Tunnel{
			Kind:       kind,
			ListenHost: listenHost,
			ListenPort: in.ListenPort,
		}
		if kind != config.TunnelDynamic {
			targetHost := strings.TrimSpace(in.TargetHost)
			if targetHost == "" {
				return nil, fmt.Errorf("tunnel[%d]: target_host is required for %s tunnel", i, kind)
			}
			if !validHost(targetHost) {
				return nil, fmt.Errorf("tunnel[%d]: invalid target_host %q", i, targetHost)
			}
			if in.TargetPort < 1 || in.TargetPort > 65535 {
				return nil, fmt.Errorf("tunnel[%d]: invalid target_port %d (must be 1-65535)", i, in.TargetPort)
			}
			t.TargetHost = targetHost
			t.TargetPort = in.TargetPort
		}
		if in.Enabled != nil {
			t.Disabled = !*in.Enabled
		}
		for j := range out {
			if sameListener(&t, &out[j]) {
				return nil, fmt.Errorf("tunnel[%d]: duplicate listener %s conflicts with tunnel[%d]", i, t.ListenAddr(), j)
			}
		}
		out = append(out, t)
	}
	return out, nil
}

func proxyEqual(a, b *config.ProxyConfig) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Kind == b.Kind && a.Addr == b.Addr && a.PortOrDefault() == b.PortOrDefault() && a.User == b.User && a.JumpHost == b.JumpHost
}

func hostConnectionChanged(before, after *config.Host, req mcp.UpdateHostRequest) bool {
	if before.Addr != after.Addr ||
		before.PortOr22() != after.PortOr22() ||
		before.User != after.User ||
		before.Auth != after.Auth ||
		before.KeyID != after.KeyID ||
		before.KeyPath != after.KeyPath ||
		!proxyEqual(config.ProxyOf(before), config.ProxyOf(after)) {
		return true
	}
	if req.Password != nil || req.Passphrase != nil {
		return true
	}
	if req.Proxy != nil && req.Proxy.Password != nil {
		return true
	}
	return false
}

// --- mcp.Backend host CRUD & metadata methods ---

func (b mcpBackend) GetHost(ctx context.Context, hostRef string, includeDeleted bool) (mcp.HostDetail, error) {
	ref := strings.TrimSpace(hostRef)
	var detail mcp.HostDetail
	var getErr error
	if err := b.a.callUI(ctx, func() {
		h, err := b.a.findMCPHostAny(ref, includeDeleted)
		if err != nil {
			getErr = err
			return
		}
		detail = b.a.hostDetailOf(h)
	}); err != nil {
		return mcp.HostDetail{}, err
	}
	return detail, getErr
}

func (b mcpBackend) CreateHost(ctx context.Context, req mcp.CreateHostRequest) (mcp.HostDetail, error) {
	var detail mcp.HostDetail
	var opErr error
	if err := b.a.callUI(ctx, func() {
		detail, opErr = b.a.createMCPHost(req)
	}); err != nil {
		return mcp.HostDetail{}, err
	}
	return detail, opErr
}

func (a *App) createMCPHost(req mcp.CreateHostRequest) (mcp.HostDetail, error) {
	addr := strings.TrimSpace(req.Addr)
	user := strings.TrimSpace(req.User)
	if addr == "" {
		return mcp.HostDetail{}, errors.New("addr is required")
	}
	if user == "" {
		return mcp.HostDetail{}, errors.New("user is required")
	}
	port := req.Port
	if port == 0 {
		port = 22
	}
	if port < 1 || port > 65535 {
		return mcp.HostDetail{}, fmt.Errorf("invalid port %d (must be 1-65535)", port)
	}

	keyIDRef := strings.TrimSpace(req.KeyID)
	keyPath := strings.TrimSpace(req.KeyPath)
	authStr := strings.ToLower(strings.TrimSpace(req.Auth))
	if authStr == "" {
		if keyIDRef != "" || keyPath != "" {
			authStr = string(config.AuthKey)
		} else {
			authStr = string(config.AuthPassword)
		}
	}
	auth := config.AuthKind(authStr)
	switch auth {
	case config.AuthPassword, config.AuthKey, config.AuthAgent:
	default:
		return mcp.HostDetail{}, fmt.Errorf("invalid auth %q (valid: password, key, agent)", req.Auth)
	}

	var keyID, keyFingerprint string
	var loginSecret string
	switch auth {
	case config.AuthPassword:
		if keyIDRef != "" || keyPath != "" || req.Passphrase != "" {
			return mcp.HostDetail{}, errors.New("key_id, key_path, and passphrase are only valid when auth is \"key\"")
		}
		loginSecret = req.Password
	case config.AuthKey:
		if req.Password != "" {
			return mcp.HostDetail{}, errors.New("password is only valid when auth is \"password\"; use passphrase for a key file")
		}
		if keyIDRef != "" && keyPath != "" {
			return mcp.HostDetail{}, errors.New("specify either key_id or key_path, not both")
		}
		if keyIDRef == "" && keyPath == "" {
			return mcp.HostDetail{}, errors.New("auth=\"key\" requires key_id or key_path")
		}
		if keyIDRef != "" {
			if req.Passphrase != "" {
				return mcp.HostDetail{}, errors.New("passphrase cannot be set with key_id; managed keys keep their passphrase in Key Manager")
			}
			k, err := a.findMCPKey(keyIDRef)
			if err != nil {
				return mcp.HostDetail{}, err
			}
			keyID, keyFingerprint = k.ID, k.Fingerprint
		} else {
			loginSecret = req.Passphrase
		}
	case config.AuthAgent:
		if req.Password != "" || req.Passphrase != "" || keyIDRef != "" || keyPath != "" {
			return mcp.HostDetail{}, errors.New("auth=\"agent\" does not take password, key_id, key_path, or passphrase")
		}
	}

	termType, err := parseTermType(req.TermType)
	if err != nil {
		return mcp.HostDetail{}, err
	}
	enc, err := parseEncoding(req.Encoding)
	if err != nil {
		return mcp.HostDetail{}, err
	}
	bs, err := parseBackspace(req.Backspace)
	if err != nil {
		return mcp.HostDetail{}, err
	}
	delKey, err := parseDeleteKey(req.Delete)
	if err != nil {
		return mcp.HostDetail{}, err
	}
	tunnels, err := parseTunnelsInput(req.Tunnels)
	if err != nil {
		return mcp.HostDetail{}, err
	}

	remember := true
	if req.RememberPassword != nil {
		remember = *req.RememberPassword
	}
	monitor := true
	if req.Monitor != nil {
		monitor = *req.Monitor
	}

	id := config.NewHostID()
	for a.hosts.Host(id) != nil {
		id += "-"
	}
	h := &config.Host{
		ID:                 id,
		Name:               strings.TrimSpace(req.Name),
		Addr:               addr,
		Port:               port,
		User:               user,
		Auth:               auth,
		KeyPath:            keyPath,
		KeyID:              keyID,
		KeyFingerprint:     keyFingerprint,
		Notes:              req.Notes,
		NoMonitor:          !monitor,
		NoRememberPassword: !remember,
		TermType:           termType,
		Encoding:           enc,
		Backspace:          bs,
		Delete:             delKey,
		Tunnels:            tunnels,
		CreatedAt:          time.Now(),
	}

	if req.Proxy != nil {
		proxyCfg, err := a.parseProxyInput(h, req.Proxy)
		if err != nil {
			return mcp.HostDetail{}, err
		}
		h.Proxy = proxyCfg
	}

	folderID, createdFolders, err := a.resolveOrCreateMCPFolder(req.Folder, req.CreateFolder)
	if err != nil {
		return mcp.HostDetail{}, err
	}
	h.Folder = folderID

	a.hosts.Add(h)
	if err := a.saveHosts(a.hosts); err != nil {
		a.hosts.Remove(h.ID)
		a.rollbackFolders(createdFolders)
		return mcp.HostDetail{}, fmt.Errorf("save hosts: %w", err)
	}
	a.openCreatedFolders(createdFolders)

	// Store credentials only after hosts.json was saved successfully.
	if h.UsesManagedKey() {
		a.keepLogin(h, "", remember, false)
	} else {
		a.keepLogin(h, loginSecret, remember, false)
	}
	if usesProxyPassword(h) && req.Proxy != nil && req.Proxy.Password != nil && *req.Proxy.Password != "" {
		a.proxySecrets()[proxySecretKey(h.ID)] = *req.Proxy.Password
		a.keepProxySecret(h, remember, false)
	}

	// When in selected-host mode, automatically grant MCP access to hosts the
	// agent itself just created so follow-up get_host/update_host/ssh_exec work.
	if a.settings.MCPHostMode == config.MCPHostsSelected && !a.settings.MCPAllowedHosts.Has(h.ID) {
		a.changeSettings(func() {
			a.settings.MCPAllowedHosts = a.settings.MCPAllowedHosts.Toggle(h.ID)
		})
	} else {
		a.redraw()
	}

	return a.hostDetailOf(h), nil
}

func (b mcpBackend) UpdateHost(ctx context.Context, req mcp.UpdateHostRequest) (mcp.HostDetail, error) {
	var detail mcp.HostDetail
	var opErr error
	if err := b.a.callUI(ctx, func() {
		detail, opErr = b.a.updateMCPHost(req)
	}); err != nil {
		return mcp.HostDetail{}, err
	}
	return detail, opErr
}

func (a *App) updateMCPHost(req mcp.UpdateHostRequest) (mcp.HostDetail, error) {
	h, err := a.findMCPHost(strings.TrimSpace(req.Host))
	if err != nil {
		return mcp.HostDetail{}, err
	}
	orig := h.Clone()
	cand := h.Clone()

	if req.Name != nil {
		cand.Name = strings.TrimSpace(*req.Name)
	}
	if req.Addr != nil {
		cand.Addr = strings.TrimSpace(*req.Addr)
		if cand.Addr == "" {
			return mcp.HostDetail{}, errors.New("addr cannot be empty")
		}
	}
	if req.Port != nil {
		if *req.Port < 1 || *req.Port > 65535 {
			return mcp.HostDetail{}, fmt.Errorf("invalid port %d (must be 1-65535)", *req.Port)
		}
		cand.Port = *req.Port
	}
	if req.User != nil {
		cand.User = strings.TrimSpace(*req.User)
		if cand.User == "" {
			return mcp.HostDetail{}, errors.New("user cannot be empty")
		}
	}
	if req.Notes != nil {
		cand.Notes = *req.Notes
	}
	if req.Monitor != nil {
		cand.NoMonitor = !*req.Monitor
	}
	if req.RememberPassword != nil {
		cand.NoRememberPassword = !*req.RememberPassword
	}
	if req.TermType != nil {
		tt, err := parseTermType(*req.TermType)
		if err != nil {
			return mcp.HostDetail{}, err
		}
		cand.TermType = tt
	}
	if req.Encoding != nil {
		enc, err := parseEncoding(*req.Encoding)
		if err != nil {
			return mcp.HostDetail{}, err
		}
		cand.Encoding = enc
	}
	if req.Backspace != nil {
		bs, err := parseBackspace(*req.Backspace)
		if err != nil {
			return mcp.HostDetail{}, err
		}
		cand.Backspace = bs
	}
	if req.Delete != nil {
		dk, err := parseDeleteKey(*req.Delete)
		if err != nil {
			return mcp.HostDetail{}, err
		}
		cand.Delete = dk
	}

	if req.Auth != nil {
		auth := config.AuthKind(strings.ToLower(strings.TrimSpace(*req.Auth)))
		switch auth {
		case config.AuthPassword, config.AuthKey, config.AuthAgent:
			cand.Auth = auth
		default:
			return mcp.HostDetail{}, fmt.Errorf("invalid auth %q (valid: password, key, agent)", *req.Auth)
		}
	}

	if req.KeyID != nil && strings.TrimSpace(*req.KeyID) != "" && req.KeyPath != nil && strings.TrimSpace(*req.KeyPath) != "" {
		return mcp.HostDetail{}, errors.New("specify either key_id or key_path, not both")
	}
	if req.KeyID != nil {
		kid := strings.TrimSpace(*req.KeyID)
		if kid != "" {
			if cand.Auth != config.AuthKey {
				return mcp.HostDetail{}, errors.New("key_id is only valid when auth is \"key\"; set auth=\"key\" as well")
			}
			k, err := a.findMCPKey(kid)
			if err != nil {
				return mcp.HostDetail{}, err
			}
			cand.KeyID = k.ID
			cand.KeyFingerprint = k.Fingerprint
			cand.KeyPath = ""
		} else {
			cand.KeyID = ""
			cand.KeyFingerprint = ""
		}
	}
	if req.KeyPath != nil {
		kp := strings.TrimSpace(*req.KeyPath)
		if kp != "" {
			if cand.Auth != config.AuthKey {
				return mcp.HostDetail{}, errors.New("key_path is only valid when auth is \"key\"; set auth=\"key\" as well")
			}
			cand.KeyPath = kp
			cand.KeyID = ""
			cand.KeyFingerprint = ""
		} else {
			cand.KeyPath = ""
		}
	}

	switch cand.Auth {
	case config.AuthPassword:
		cand.KeyID, cand.KeyFingerprint, cand.KeyPath = "", "", ""
		if req.Passphrase != nil && *req.Passphrase != "" {
			return mcp.HostDetail{}, errors.New("passphrase is only valid when auth is \"key\"")
		}
	case config.AuthKey:
		if req.Password != nil && *req.Password != "" {
			return mcp.HostDetail{}, errors.New("password is only valid when auth is \"password\"; use passphrase for a key file")
		}
		if cand.KeyID == "" && cand.KeyPath == "" {
			return mcp.HostDetail{}, errors.New("auth=\"key\" requires key_id or key_path")
		}
		if cand.UsesManagedKey() && req.Passphrase != nil && *req.Passphrase != "" {
			return mcp.HostDetail{}, errors.New("passphrase cannot be set with key_id; managed keys keep their passphrase in Key Manager")
		}
	case config.AuthAgent:
		cand.KeyID, cand.KeyFingerprint, cand.KeyPath = "", "", ""
		if (req.Password != nil && *req.Password != "") || (req.Passphrase != nil && *req.Passphrase != "") {
			return mcp.HostDetail{}, errors.New("auth=\"agent\" does not take password or passphrase")
		}
	}

	if req.Proxy != nil {
		proxyCfg, err := a.parseProxyInput(cand, req.Proxy)
		if err != nil {
			return mcp.HostDetail{}, err
		}
		cand.Proxy = proxyCfg
	}
	if req.Tunnels != nil {
		tunnels, err := parseTunnelsInput(*req.Tunnels)
		if err != nil {
			return mcp.HostDetail{}, err
		}
		cand.Tunnels = tunnels
	}

	var createdFolders []*config.Folder
	if req.Folder != nil {
		folderID, created, err := a.resolveOrCreateMCPFolder(*req.Folder, req.CreateFolder)
		if err != nil {
			return mcp.HostDetail{}, err
		}
		cand.Folder = folderID
		createdFolders = created
	}

	*h = *cand
	if err := a.saveHosts(a.hosts); err != nil {
		*h = *orig
		a.rollbackFolders(createdFolders)
		return mcp.HostDetail{}, fmt.Errorf("save hosts: %w", err)
	}
	a.openCreatedFolders(createdFolders)

	// Update credentials carefully: never wipe untouched secrets on partial updates.
	a.applyMCPUpdatedSecrets(orig, h, req)

	if hostConnectionChanged(orig, h, req) {
		a.evictPooledHost(h.ID)
	}
	a.redraw()
	return a.hostDetailOf(h), nil
}

func (a *App) applyMCPUpdatedSecrets(orig, h *config.Host, req mcp.UpdateHostRequest) {
	remember := h.RemembersPassword()
	rememberChanged := orig.RemembersPassword() != remember

	switch {
	case h.Auth == config.AuthAgent || h.UsesManagedKey():
		delete(a.secrets.untried, h.ID)
		delete(a.passwords, h.ID)
		a.deleteSecret(hostSecretKey(h.ID, secretPassword))
		a.deleteSecret(hostSecretKey(h.ID, secretPassphrase))

	case h.Auth == config.AuthPassword:
		if orig.Auth == config.AuthKey {
			a.deleteSecret(hostSecretKey(h.ID, secretPassphrase))
		}
		if req.Password != nil {
			a.keepLogin(h, *req.Password, remember, false)
		} else if orig.Auth != config.AuthPassword {
			delete(a.secrets.untried, h.ID)
			delete(a.passwords, h.ID)
		} else if rememberChanged {
			key := hostSecretKey(h.ID, secretPassword)
			if !remember {
				a.deleteSecret(key)
			} else if pw := a.passwords[h.ID]; pw != "" {
				a.setSecret(key, pw)
			}
		}

	case h.Auth == config.AuthKey: // key file
		if orig.Auth == config.AuthPassword {
			a.deleteSecret(hostSecretKey(h.ID, secretPassword))
		}
		if req.Passphrase != nil {
			a.keepLogin(h, *req.Passphrase, remember, false)
		} else if orig.Auth != config.AuthKey || orig.UsesManagedKey() {
			delete(a.secrets.untried, h.ID)
			delete(a.passwords, h.ID)
		} else if rememberChanged {
			key := hostSecretKey(h.ID, secretPassphrase)
			if !remember {
				a.deleteSecret(key)
			} else if pp := a.passwords[h.ID]; pp != "" {
				a.setSecret(key, pp)
			}
		}
	}

	// Proxy password handling.
	proxyKey := hostSecretKey(h.ID, secretProxyPassword)
	memProxyKey := proxySecretKey(h.ID)
	switch {
	case !usesProxyPassword(h):
		delete(a.secrets.untried, memProxyKey)
		delete(a.proxySecrets(), memProxyKey)
		a.deleteSecret(proxyKey)
	case req.Proxy != nil && req.Proxy.Password != nil:
		if *req.Proxy.Password == "" {
			delete(a.proxySecrets(), memProxyKey)
		} else {
			a.proxySecrets()[memProxyKey] = *req.Proxy.Password
		}
		a.keepProxySecret(h, remember, false)
	case rememberChanged:
		if !remember {
			a.deleteSecret(proxyKey)
		} else if pw := a.proxySecrets()[memProxyKey]; pw != "" {
			a.setSecret(proxyKey, pw)
		}
	}
}

func (b mcpBackend) DeleteHost(ctx context.Context, hostRef string, permanent bool) (mcp.DeleteHostResult, error) {
	var res mcp.DeleteHostResult
	var opErr error
	if err := b.a.callUI(ctx, func() {
		res, opErr = b.a.deleteMCPHost(strings.TrimSpace(hostRef), permanent)
	}); err != nil {
		return mcp.DeleteHostResult{}, err
	}
	return res, opErr
}

func (a *App) deleteMCPHost(ref string, permanent bool) (mcp.DeleteHostResult, error) {
	h, err := a.findMCPHostAny(ref, permanent)
	if err != nil {
		return mcp.DeleteHostResult{}, err
	}
	dependents := a.mcpJumpDependents(h)
	res := mcp.DeleteHostResult{
		HostID:         h.ID,
		Name:           h.Title(),
		Target:         h.Target(),
		Permanent:      permanent,
		Deleted:        true,
		Restorable:     !permanent,
		JumpDependents: dependents,
	}

	if !permanent {
		prevDeletedAt := h.DeletedAt
		a.hosts.SoftDelete(h.ID, time.Now())
		if err := a.saveHosts(a.hosts); err != nil {
			h.DeletedAt = prevDeletedAt
			return mcp.DeleteHostResult{}, fmt.Errorf("save hosts: %w", err)
		}
		a.evictPooledHost(h.ID)
		a.redraw()
		return res, nil
	}

	idx := slices.Index(a.hosts.Hosts, h)
	a.hosts.Remove(h.ID)
	if err := a.saveHosts(a.hosts); err != nil {
		if idx >= 0 && idx <= len(a.hosts.Hosts) {
			a.hosts.Hosts = slices.Insert(a.hosts.Hosts, idx, h)
		} else {
			a.hosts.Hosts = append(a.hosts.Hosts, h)
		}
		return mcp.DeleteHostResult{}, fmt.Errorf("save hosts: %w", err)
	}

	delete(a.passwords, h.ID)
	delete(a.passwords, proxySecretKey(h.ID))
	delete(a.secrets.untried, h.ID)
	delete(a.secrets.untried, proxySecretKey(h.ID))
	a.deleteHostSecrets(h.ID)
	a.deleteHostHistory(h.ID)
	a.evictPooledHost(h.ID)
	if a.settings.MCPAllowedHosts.Has(h.ID) {
		a.changeSettings(func() {
			a.settings.MCPAllowedHosts = a.settings.MCPAllowedHosts.Toggle(h.ID)
		})
	} else {
		a.redraw()
	}
	return res, nil
}

func (b mcpBackend) RestoreHost(ctx context.Context, hostRef string) (mcp.HostDetail, error) {
	var detail mcp.HostDetail
	var opErr error
	if err := b.a.callUI(ctx, func() {
		h, err := b.a.findMCPDeletedHost(strings.TrimSpace(hostRef))
		if err != nil {
			opErr = err
			return
		}
		prevDeletedAt := h.DeletedAt
		b.a.hosts.Restore(h.ID)
		if err := b.a.saveHosts(b.a.hosts); err != nil {
			h.DeletedAt = prevDeletedAt
			opErr = fmt.Errorf("save hosts: %w", err)
			return
		}
		b.a.redraw()
		detail = b.a.hostDetailOf(h)
	}); err != nil {
		return mcp.HostDetail{}, err
	}
	return detail, opErr
}

func (b mcpBackend) ListFolders(ctx context.Context, query string) ([]mcp.FolderInfo, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	var out []mcp.FolderInfo
	err := b.a.callUI(ctx, func() {
		counts := map[string]int{}
		for _, h := range b.a.hosts.Live() {
			if b.a.settings.MCPHostAllowed(h.ID) {
				counts[b.a.folderOf(h)]++
			}
		}
		folders := b.a.allFolders()
		out = make([]mcp.FolderInfo, 0, len(folders))
		for _, f := range folders {
			label := b.a.folderPathLabel(f.ID)
			if q != "" {
				hay := strings.ToLower(f.ID + "\n" + f.Name + "\n" + label)
				if !strings.Contains(hay, q) {
					continue
				}
			}
			parent := ""
			if chain := b.a.hosts.FolderPath(f.ID); len(chain) > 1 {
				parent = chain[len(chain)-2].ID
			}
			out = append(out, mcp.FolderInfo{
				ID:        f.ID,
				Name:      f.Name,
				ParentID:  parent,
				Path:      label,
				HostCount: counts[f.ID],
			})
		}
	})
	return out, err
}

func (b mcpBackend) ListKeys(ctx context.Context, query string) ([]mcp.KeyInfo, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	var out []mcp.KeyInfo
	err := b.a.callUI(ctx, func() {
		keys := b.a.keys.Sorted()
		out = make([]mcp.KeyInfo, 0, len(keys))
		for _, k := range keys {
			if q != "" {
				hay := strings.ToLower(strings.Join([]string{k.ID, k.Name, k.Type, k.Fingerprint}, "\n"))
				if !strings.Contains(hay, q) {
					continue
				}
			}
			out = append(out, mcp.KeyInfo{
				ID:          k.ID,
				Name:        k.Name,
				Type:        k.Type,
				Bits:        k.Bits,
				Fingerprint: k.Fingerprint,
				Encrypted:   k.Encrypted,
			})
		}
	})
	return out, err
}
