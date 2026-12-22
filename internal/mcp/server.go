package mcp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// ProtocolVersion is the MCP protocol revision advertised on initialize.
	ProtocolVersion = "2025-03-26"
	// MaxRequestBytes limits incoming JSON-RPC message lines.
	MaxRequestBytes = 1 * 1024 * 1024
)

// DefaultSocketPath returns the local IPC Unix socket path for configDir.
// On platforms with a short sockaddr_un path limit (104 bytes on macOS), very
// deep config paths transparently fall back to a deterministic short socket
// path derived from configDir's hash.
func DefaultSocketPath(configDir string) string {
	candidate := filepath.Join(configDir, "mcp.sock")
	if len(candidate) <= 95 {
		return candidate
	}
	sum := sha256.Sum256([]byte(configDir))
	return filepath.Join(shortTempDir(), fmt.Sprintf("finallyshell-mcp-%x.sock", sum[:8]))
}

// HostInfo is the sanitized metadata list_hosts exposes to MCP clients.
// Secrets (passwords, passphrases, private keys) are never included.
type HostInfo struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Folder     string `json:"folder,omitempty"`
	Addr       string `json:"addr"`
	Port       int    `json:"port"`
	User       string `json:"user"`
	Auth       string `json:"auth"`
	Notes      string `json:"notes,omitempty"`
	Connected  bool   `json:"connected"`
	HasJump    bool   `json:"has_jump,omitempty"`
	HasProxy   bool   `json:"has_proxy,omitempty"`
	ExecPolicy string `json:"exec_policy"`
	Deleted    bool   `json:"deleted,omitempty"`
	DeletedAt  string `json:"deleted_at,omitempty"`
}

// SessionInfo describes an open tab in Finallyshell for list_sessions.
type SessionInfo struct {
	SessionID int64  `json:"session_id"`
	HostID    string `json:"host_id,omitempty"`
	Name      string `json:"name"`
	Target    string `json:"target"`
	Status    string `json:"status"`
	Connected bool   `json:"connected"`
	Cwd       string `json:"cwd,omitempty"`
}

// ApprovalRequest asks the UI to confirm a dangerous command before execution.
type ApprovalRequest struct {
	HostID   string
	HostName string
	Target   string
	Command  string
	Cwd      string
	Match    DangerMatch
}

// Backend bridges the MCP protocol server to Finallyshell's app state, SSH
// connections, SFTP clients, and UI confirmation dialogs.
type Backend interface {
	ServerVersion() string
	ListHosts(ctx context.Context, query, folder string, includeDeleted bool) ([]HostInfo, error)
	GetHost(ctx context.Context, hostRef string, includeDeleted bool) (HostDetail, error)
	CreateHost(ctx context.Context, req CreateHostRequest) (HostDetail, error)
	UpdateHost(ctx context.Context, req UpdateHostRequest) (HostDetail, error)
	DeleteHost(ctx context.Context, hostRef string, permanent bool) (DeleteHostResult, error)
	RestoreHost(ctx context.Context, hostRef string) (HostDetail, error)
	ListFolders(ctx context.Context, query string) ([]FolderInfo, error)
	ListKeys(ctx context.Context, query string) ([]KeyInfo, error)
	ListSessions(ctx context.Context) ([]SessionInfo, error)
	ResolveHost(ctx context.Context, hostRef string) (HostInfo, error)
	ApproveDangerous(ctx context.Context, req ApprovalRequest) (bool, error)
	Exec(ctx context.Context, hostID, command, cwd string, timeout time.Duration) (ExecResult, error)
	SFTPList(ctx context.Context, hostID, dirPath string) (SFTPListResult, error)
	SFTPRead(ctx context.Context, hostID, filePath string, startLine, maxLines int) (SFTPReadResult, error)
}

// Server serves newline-delimited MCP JSON-RPC 2.0 over a private local Unix
// Domain Socket (0600, no TCP port opened) for `Finallyshell --mcp-stdio`.
type Server struct {
	backend    Backend
	audit      *AuditLog
	socketPath string

	ln     net.Listener
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu     sync.Mutex
	conns  map[net.Conn]struct{}
	closed bool
}

// Start binds a private local Unix Domain Socket MCP server at socketPath.
func Start(socketPath string, backend Backend, audit *AuditLog) (*Server, error) {
	if socketPath == "" {
		return nil, errors.New("socket path is required")
	}
	if err := os.MkdirAll(filepath.Dir(socketPath), 0o700); err != nil {
		return nil, fmt.Errorf("create MCP socket dir: %w", err)
	}
	// Check whether an existing socket file belongs to a live instance or is stale.
	if _, err := os.Stat(socketPath); err == nil {
		probe, dialErr := net.DialTimeout("unix", socketPath, 200*time.Millisecond)
		if dialErr == nil {
			_ = probe.Close()
			return nil, fmt.Errorf("MCP socket already in use: %s", socketPath)
		}
		if rmErr := os.Remove(socketPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return nil, fmt.Errorf("remove stale MCP socket: %w", rmErr)
		}
	}

	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, err
	}
	restrictSocketPermissions(socketPath)

	if audit == nil {
		audit = NewAuditLog(nil)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{
		backend:    backend,
		audit:      audit,
		socketPath: socketPath,
		ln:         ln,
		ctx:        ctx,
		cancel:     cancel,
		conns:      map[net.Conn]struct{}{},
	}
	s.wg.Add(1)
	go s.acceptLoop()
	return s, nil
}

// SocketPath returns the bound local Unix socket path.
func (s *Server) SocketPath() string { return s.socketPath }

// Close shuts down the local IPC socket, disconnects active stdio bridges,
// removes the socket file, and cancels active MCP commands.
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	conns := make([]net.Conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()

	s.cancel()
	s.audit.CancelAll()
	err := s.ln.Close()
	for _, c := range conns {
		_ = c.Close()
	}
	s.wg.Wait()
	_ = os.Remove(s.socketPath)
	return err
}

func (s *Server) acceptLoop() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = conn.Close()
			return
		}
		s.conns[conn] = struct{}{}
		s.mu.Unlock()

		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer func() {
				s.mu.Lock()
				delete(s.conns, conn)
				s.mu.Unlock()
				_ = conn.Close()
			}()
			s.serveConn(conn)
		}()
	}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

const (
	errCodeParse          = -32700
	errCodeInvalidRequest = -32600
	errCodeMethodNotFound = -32601
	errCodeInvalidParams  = -32602
	errCodeInternal       = -32603
)

func (s *Server) serveConn(conn net.Conn) {
	connCtx, connCancel := context.WithCancel(s.ctx)
	defer connCancel()

	var (
		writeMu  sync.Mutex
		inflMu   sync.Mutex
		inflight = map[string]context.CancelFunc{}
		reqWG    sync.WaitGroup
	)
	writeLine := func(v any) {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(v); err != nil {
			return
		}
		writeMu.Lock()
		_, _ = conn.Write(buf.Bytes())
		writeMu.Unlock()
	}

	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 64*1024), MaxRequestBytes)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		if strings.HasPrefix(line, "[") {
			var batch []rpcRequest
			if err := json.Unmarshal([]byte(line), &batch); err != nil {
				writeLine(rpcResponse{
					JSONRPC: "2.0",
					Error:   &rpcError{Code: errCodeParse, Message: "invalid JSON batch: " + err.Error()},
				})
				continue
			}
			if len(batch) == 0 {
				writeLine(rpcResponse{
					JSONRPC: "2.0",
					Error:   &rpcError{Code: errCodeInvalidRequest, Message: "empty batch"},
				})
				continue
			}
			reqWG.Add(1)
			go func(reqs []rpcRequest) {
				defer reqWG.Done()
				var resps []rpcResponse
				for _, req := range reqs {
					if resp, ok := s.dispatch(connCtx, req); ok {
						resps = append(resps, resp)
					}
				}
				if len(resps) > 0 {
					writeLine(resps)
				}
			}(batch)
			continue
		}

		var req rpcRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			writeLine(rpcResponse{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: errCodeParse, Message: "invalid JSON: " + err.Error()},
			})
			continue
		}

		if req.Method == "notifications/cancelled" {
			var p struct {
				RequestID json.RawMessage `json:"requestId"`
			}
			if err := json.Unmarshal(req.Params, &p); err == nil && len(p.RequestID) > 0 {
				key := normalizeID(p.RequestID)
				inflMu.Lock()
				cancel := inflight[key]
				inflMu.Unlock()
				if cancel != nil {
					cancel()
				}
			}
			continue
		}

		reqWG.Add(1)
		go func(r rpcRequest) {
			defer reqWG.Done()
			reqCtx, reqCancel := context.WithCancel(connCtx)
			defer reqCancel()

			key := normalizeID(r.ID)
			if key != "" {
				inflMu.Lock()
				inflight[key] = reqCancel
				inflMu.Unlock()
				defer func() {
					inflMu.Lock()
					delete(inflight, key)
					inflMu.Unlock()
				}()
			}

			if resp, ok := s.dispatch(reqCtx, r); ok {
				writeLine(resp)
			}
		}(req)
	}

	// Client disconnected: cancel any still-running commands or pending approval modals.
	connCancel()
	reqWG.Wait()
}

func normalizeID(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	return trimmed
}

func initializeResult(version string, params json.RawMessage) map[string]any {
	if version == "" {
		version = "0.0.0"
	}
	proto := ProtocolVersion
	var initParams struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if err := json.Unmarshal(params, &initParams); err == nil {
		switch initParams.ProtocolVersion {
		case "2024-11-05", "2025-03-26", "2025-06-18":
			proto = initParams.ProtocolVersion
		}
	}
	return map[string]any{
		"protocolVersion": proto,
		"capabilities": map[string]any{
			"tools": map[string]any{
				"listChanged": false,
			},
		},
		"serverInfo": map[string]any{
			"name":    "finallyshell",
			"version": version,
		},
		"instructions": "Finallyshell local SSH/SFTP MCP server. Use list_hosts, get_host, list_folders, and list_keys to inspect saved servers and metadata; create_host, update_host, delete_host, and restore_host to manage saved SSH hosts (credentials are write-only and never returned); and ssh_exec, sftp_list, or sftp_read to operate on allowed servers. High-risk SSH commands and permanent host deletion require interactive approval inside Finallyshell.",
	}
}

func (s *Server) dispatch(ctx context.Context, req rpcRequest) (rpcResponse, bool) {
	isNotification := normalizeID(req.ID) == ""
	if req.JSONRPC != "" && req.JSONRPC != "2.0" {
		if isNotification {
			return rpcResponse{}, false
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: errCodeInvalidRequest, Message: "jsonrpc must be 2.0"},
		}, true
	}

	switch req.Method {
	case "initialize":
		ver := ""
		if s.backend != nil {
			ver = s.backend.ServerVersion()
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  initializeResult(ver, req.Params),
		}, !isNotification

	case "notifications/initialized", "notifications/cancelled":
		return rpcResponse{}, false

	case "ping":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{},
		}, !isNotification

	case "tools/list":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": toolDefinitions(),
			},
		}, !isNotification

	case "tools/call":
		if isNotification {
			return rpcResponse{}, false
		}
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil || p.Name == "" {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: errCodeInvalidParams, Message: "tools/call requires name"},
			}, true
		}
		result, rpcErr := s.callTool(ctx, p.Name, p.Arguments)
		if rpcErr != nil {
			return rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: rpcErr}, true
		}
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result}, true

	default:
		if isNotification {
			return rpcResponse{}, false
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: errCodeMethodNotFound, Message: "method not found: " + req.Method},
		}, true
	}
}

type toolResult struct {
	Content []toolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

type toolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func jsonToolResult(v any) toolResult {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
	return toolResult{
		Content: []toolContent{{Type: "text", Text: strings.TrimSuffix(buf.String(), "\n")}},
	}
}

func errorToolResult(msg string) toolResult {
	return toolResult{
		Content: []toolContent{{Type: "text", Text: msg}},
		IsError: true,
	}
}

func (s *Server) callTool(ctx context.Context, name string, rawArgs json.RawMessage) (toolResult, *rpcError) {
	if s.backend == nil {
		return errorToolResult("MCP backend unavailable"), nil
	}
	if len(rawArgs) == 0 || string(rawArgs) == "null" {
		rawArgs = json.RawMessage(`{}`)
	}

	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	switch name {
	case "list_hosts":
		var args struct {
			Query          string `json:"query"`
			Folder         string `json:"folder"`
			IncludeDeleted bool   `json:"include_deleted"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return errorToolResult("invalid arguments: " + err.Error()), nil
		}
		detail := strings.TrimSpace(args.Query)
		if args.Folder != "" {
			if detail != "" {
				detail += " · "
			}
			detail += "folder:" + args.Folder
		}
		if args.IncludeDeleted {
			if detail != "" {
				detail += " · "
			}
			detail += "include_deleted"
		}
		id := s.audit.Start(name, "", detail, false, cancel)
		hosts, err := s.backend.ListHosts(callCtx, args.Query, args.Folder, args.IncludeDeleted)
		if err != nil {
			s.audit.Finish(id, AuditError, "", 0, false, err.Error())
			return errorToolResult(err.Error()), nil
		}
		if hosts == nil {
			hosts = []HostInfo{}
		}
		s.audit.Finish(id, AuditOK, "", 0, false, "")
		return jsonToolResult(map[string]any{
			"count": len(hosts),
			"hosts": hosts,
		}), nil

	case "get_host":
		var args struct {
			Host           string `json:"host"`
			IncludeDeleted bool   `json:"include_deleted"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return errorToolResult("invalid arguments: " + err.Error()), nil
		}
		args.Host = strings.TrimSpace(args.Host)
		if args.Host == "" {
			return errorToolResult("host is required"), nil
		}
		id := s.audit.Start(name, args.Host, "", false, cancel)
		detail, err := s.backend.GetHost(callCtx, args.Host, args.IncludeDeleted)
		if err != nil {
			s.audit.Finish(id, AuditError, args.Host, 0, false, err.Error())
			return errorToolResult(err.Error()), nil
		}
		s.audit.Finish(id, AuditOK, detail.Name, 0, false, "")
		return jsonToolResult(detail), nil

	case "create_host":
		var args CreateHostRequest
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return errorToolResult("invalid arguments: " + err.Error()), nil
		}
		if strings.TrimSpace(args.Addr) == "" || strings.TrimSpace(args.User) == "" {
			return errorToolResult("addr and user are required"), nil
		}
		auditDetail := sanitizeCreateAuditDetail(args)
		id := s.audit.Start(name, strings.TrimSpace(args.Name), auditDetail, false, cancel)
		created, err := s.backend.CreateHost(callCtx, args)
		if err != nil {
			s.audit.Finish(id, AuditError, strings.TrimSpace(args.Name), 0, false, err.Error())
			return errorToolResult(err.Error()), nil
		}
		s.audit.Finish(id, AuditOK, created.Name, 0, false, "")
		return jsonToolResult(created), nil

	case "update_host":
		var args UpdateHostRequest
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return errorToolResult("invalid arguments: " + err.Error()), nil
		}
		args.Host = strings.TrimSpace(args.Host)
		if args.Host == "" {
			return errorToolResult("host is required"), nil
		}
		id := s.audit.Start(name, args.Host, sanitizeUpdateAuditDetail(args), false, cancel)
		updated, err := s.backend.UpdateHost(callCtx, args)
		if err != nil {
			s.audit.Finish(id, AuditError, args.Host, 0, false, err.Error())
			return errorToolResult(err.Error()), nil
		}
		s.audit.Finish(id, AuditOK, updated.Name, 0, false, "")
		return jsonToolResult(updated), nil

	case "delete_host":
		var args struct {
			Host      string `json:"host"`
			Permanent bool   `json:"permanent"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return errorToolResult("invalid arguments: " + err.Error()), nil
		}
		args.Host = strings.TrimSpace(args.Host)
		if args.Host == "" {
			return errorToolResult("host is required"), nil
		}
		auditDetail := "soft delete"
		if args.Permanent {
			auditDetail = "permanent delete"
		}
		id := s.audit.Start(name, args.Host, auditDetail, args.Permanent, cancel)
		targetRef := args.Host
		if args.Permanent {
			hostDetail, err := s.backend.GetHost(callCtx, args.Host, true)
			if err != nil {
				s.audit.Finish(id, AuditError, args.Host, 0, false, err.Error())
				return errorToolResult(err.Error()), nil
			}
			target := fmt.Sprintf("%s@%s:%d", hostDetail.User, hostDetail.Addr, hostDetail.Port)
			reason := "Permanently delete saved host and its stored credentials (cannot be undone)"
			if len(hostDetail.JumpDependents) > 0 {
				reason += "; used as jump host by: " + strings.Join(hostDetail.JumpDependents, ", ")
			}
			summary := fmt.Sprintf("delete_host --permanent %s (%s · %s)", hostDetail.ID, hostDetail.Name, target)
			if hostDetail.Folder != "" {
				summary += "\nfolder: " + hostDetail.Folder
			}
			if len(hostDetail.JumpDependents) > 0 {
				summary += "\njump_dependents: " + strings.Join(hostDetail.JumpDependents, ", ")
			}
			approved, err := s.backend.ApproveDangerous(callCtx, ApprovalRequest{
				HostID:   hostDetail.ID,
				HostName: hostDetail.Name,
				Target:   target,
				Command:  summary,
				Match: DangerMatch{
					Rule:   DangerRuleDeleteHostPermanent,
					Reason: reason,
				},
			})
			if err != nil {
				s.audit.Finish(id, AuditDenied, hostDetail.Name, 0, false, err.Error())
				return errorToolResult("permanent host deletion approval failed: " + err.Error()), nil
			}
			if !approved {
				s.audit.Finish(id, AuditDenied, hostDetail.Name, 0, false, "rejected by user")
				return errorToolResult("permanent host deletion rejected by user"), nil
			}
			targetRef = hostDetail.ID
		}
		res, err := s.backend.DeleteHost(callCtx, targetRef, args.Permanent)
		if err != nil {
			s.audit.Finish(id, AuditError, args.Host, 0, false, err.Error())
			return errorToolResult(err.Error()), nil
		}
		s.audit.Finish(id, AuditOK, res.Name, 0, false, "")
		return jsonToolResult(res), nil

	case "restore_host":
		var args struct {
			Host string `json:"host"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return errorToolResult("invalid arguments: " + err.Error()), nil
		}
		args.Host = strings.TrimSpace(args.Host)
		if args.Host == "" {
			return errorToolResult("host is required"), nil
		}
		id := s.audit.Start(name, args.Host, "restore", false, cancel)
		restored, err := s.backend.RestoreHost(callCtx, args.Host)
		if err != nil {
			s.audit.Finish(id, AuditError, args.Host, 0, false, err.Error())
			return errorToolResult(err.Error()), nil
		}
		s.audit.Finish(id, AuditOK, restored.Name, 0, false, "")
		return jsonToolResult(restored), nil

	case "list_folders":
		var args struct {
			Query string `json:"query"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return errorToolResult("invalid arguments: " + err.Error()), nil
		}
		id := s.audit.Start(name, "", strings.TrimSpace(args.Query), false, cancel)
		folders, err := s.backend.ListFolders(callCtx, args.Query)
		if err != nil {
			s.audit.Finish(id, AuditError, "", 0, false, err.Error())
			return errorToolResult(err.Error()), nil
		}
		if folders == nil {
			folders = []FolderInfo{}
		}
		s.audit.Finish(id, AuditOK, "", 0, false, "")
		return jsonToolResult(map[string]any{
			"count":   len(folders),
			"folders": folders,
		}), nil

	case "list_keys":
		var args struct {
			Query string `json:"query"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return errorToolResult("invalid arguments: " + err.Error()), nil
		}
		id := s.audit.Start(name, "", strings.TrimSpace(args.Query), false, cancel)
		keys, err := s.backend.ListKeys(callCtx, args.Query)
		if err != nil {
			s.audit.Finish(id, AuditError, "", 0, false, err.Error())
			return errorToolResult(err.Error()), nil
		}
		if keys == nil {
			keys = []KeyInfo{}
		}
		s.audit.Finish(id, AuditOK, "", 0, false, "")
		return jsonToolResult(map[string]any{
			"count": len(keys),
			"keys":  keys,
		}), nil

	case "list_sessions":
		id := s.audit.Start(name, "", "", false, cancel)
		sessions, err := s.backend.ListSessions(callCtx)
		if err != nil {
			s.audit.Finish(id, AuditError, "", 0, false, err.Error())
			return errorToolResult(err.Error()), nil
		}
		if sessions == nil {
			sessions = []SessionInfo{}
		}
		s.audit.Finish(id, AuditOK, "", 0, false, "")
		return jsonToolResult(map[string]any{
			"count":    len(sessions),
			"sessions": sessions,
		}), nil

	case "ssh_exec":
		var args struct {
			Host       string `json:"host"`
			Command    string `json:"command"`
			Cwd        string `json:"cwd"`
			TimeoutSec int    `json:"timeout_sec"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return errorToolResult("invalid arguments: " + err.Error()), nil
		}
		args.Host = strings.TrimSpace(args.Host)
		args.Command = strings.TrimSpace(args.Command)
		if args.Host == "" || args.Command == "" {
			return errorToolResult("host and command are required"), nil
		}

		match, dangerous := CheckDangerous(args.Command)
		id := s.audit.Start(name, args.Host, args.Command, dangerous, cancel)

		hostInfo, err := s.backend.ResolveHost(callCtx, args.Host)
		if err != nil {
			s.audit.Finish(id, AuditError, args.Host, 0, false, err.Error())
			return errorToolResult(err.Error()), nil
		}

		if dangerous {
			target := fmt.Sprintf("%s@%s:%d", hostInfo.User, hostInfo.Addr, hostInfo.Port)
			approved, err := s.backend.ApproveDangerous(callCtx, ApprovalRequest{
				HostID:   hostInfo.ID,
				HostName: hostInfo.Name,
				Target:   target,
				Command:  args.Command,
				Cwd:      args.Cwd,
				Match:    match,
			})
			if err != nil {
				s.audit.Finish(id, AuditDenied, hostInfo.Name, 0, false, err.Error())
				return errorToolResult("dangerous command approval failed: " + err.Error()), nil
			}
			if !approved {
				s.audit.Finish(id, AuditDenied, hostInfo.Name, 0, false, "rejected by user: "+match.Reason)
				return errorToolResult("command rejected by user (" + match.Reason + ")"), nil
			}
		}

		timeout := DefaultExecTimeout
		if args.TimeoutSec > 0 {
			timeout = time.Duration(args.TimeoutSec) * time.Second
		}
		res, err := s.backend.Exec(callCtx, hostInfo.ID, args.Command, args.Cwd, timeout)
		if err != nil {
			s.audit.Finish(id, AuditError, hostInfo.Name, 0, false, err.Error())
			return errorToolResult(err.Error()), nil
		}
		res.HostID = hostInfo.ID
		res.HostName = hostInfo.Name
		status := AuditOK
		errMsg := ""
		if res.TimedOut {
			status = AuditError
			errMsg = "command timed out"
		}
		s.audit.Finish(id, status, hostInfo.Name, res.ExitCode, !res.TimedOut, errMsg)
		return jsonToolResult(res), nil

	case "sftp_list":
		var args struct {
			Host string `json:"host"`
			Path string `json:"path"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return errorToolResult("invalid arguments: " + err.Error()), nil
		}
		args.Host = strings.TrimSpace(args.Host)
		if args.Host == "" {
			return errorToolResult("host is required"), nil
		}
		id := s.audit.Start(name, args.Host, args.Path, false, cancel)
		hostInfo, err := s.backend.ResolveHost(callCtx, args.Host)
		if err != nil {
			s.audit.Finish(id, AuditError, args.Host, 0, false, err.Error())
			return errorToolResult(err.Error()), nil
		}
		res, err := s.backend.SFTPList(callCtx, hostInfo.ID, args.Path)
		if err != nil {
			s.audit.Finish(id, AuditError, hostInfo.Name, 0, false, err.Error())
			return errorToolResult(err.Error()), nil
		}
		res.HostID = hostInfo.ID
		res.HostName = hostInfo.Name
		s.audit.Finish(id, AuditOK, hostInfo.Name, 0, false, "")
		return jsonToolResult(res), nil

	case "sftp_read":
		var args struct {
			Host      string `json:"host"`
			Path      string `json:"path"`
			StartLine int    `json:"start_line"`
			MaxLines  int    `json:"max_lines"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return errorToolResult("invalid arguments: " + err.Error()), nil
		}
		args.Host = strings.TrimSpace(args.Host)
		args.Path = strings.TrimSpace(args.Path)
		if args.Host == "" || args.Path == "" {
			return errorToolResult("host and path are required"), nil
		}
		id := s.audit.Start(name, args.Host, args.Path, false, cancel)
		hostInfo, err := s.backend.ResolveHost(callCtx, args.Host)
		if err != nil {
			s.audit.Finish(id, AuditError, args.Host, 0, false, err.Error())
			return errorToolResult(err.Error()), nil
		}
		res, err := s.backend.SFTPRead(callCtx, hostInfo.ID, args.Path, args.StartLine, args.MaxLines)
		if err != nil {
			s.audit.Finish(id, AuditError, hostInfo.Name, 0, false, err.Error())
			return errorToolResult(err.Error()), nil
		}
		res.HostID = hostInfo.ID
		res.HostName = hostInfo.Name
		s.audit.Finish(id, AuditOK, hostInfo.Name, 0, false, "")
		return jsonToolResult(res), nil

	default:
		return toolResult{}, &rpcError{Code: errCodeMethodNotFound, Message: "unknown tool: " + name}
	}
}

func toolDefinitions() []map[string]any {
	tools := []map[string]any{
		{
			"name":        "list_hosts",
			"description": "List saved SSH servers accessible to MCP (credentials are never exposed). Use the returned id or name in get_host, update_host, delete_host, ssh_exec, sftp_list, and sftp_read.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{
						"type":        "string",
						"description": "Optional substring filter matching host name, address, user, or notes.",
					},
					"folder": map[string]any{
						"type":        "string",
						"description": "Optional folder path substring filter.",
					},
					"include_deleted": map[string]any{
						"type":        "boolean",
						"description": "When true, also include soft-deleted hosts (default false).",
					},
				},
			},
		},
	}
	tools = append(tools, hostCRUDToolDefinitions()...)
	tools = append(tools,
		map[string]any{
			"name":        "list_sessions",
			"description": "List currently open SSH session tabs in Finallyshell along with connection status and working directory.",
			"inputSchema": map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		map[string]any{
			"name":        "ssh_exec",
			"description": "Execute a non-interactive shell command on an allowed SSH server over an isolated exec channel and return exit_code, stdout, and stderr. High-risk commands pause for interactive user approval in Finallyshell.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"host", "command"},
				"properties": map[string]any{
					"host": map[string]any{
						"type":        "string",
						"description": "Host ID or unique name returned by list_hosts.",
					},
					"command": map[string]any{
						"type":        "string",
						"description": "Shell command to run on the remote host.",
					},
					"cwd": map[string]any{
						"type":        "string",
						"description": "Optional remote working directory to cd into before running command.",
					},
					"timeout_sec": map[string]any{
						"type":        "integer",
						"description": "Optional execution timeout in seconds (default 30, max 300).",
					},
				},
			},
		},
		map[string]any{
			"name":        "sftp_list",
			"description": "List directory entries on an allowed SSH server over SFTP.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"host"},
				"properties": map[string]any{
					"host": map[string]any{
						"type":        "string",
						"description": "Host ID or unique name returned by list_hosts.",
					},
					"path": map[string]any{
						"type":        "string",
						"description": "Remote directory path (defaults to the remote user's home directory).",
					},
				},
			},
		},
		map[string]any{
			"name":        "sftp_read",
			"description": "Read a UTF-8 text file from an allowed SSH server over SFTP with optional line range (binary files are rejected).",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"host", "path"},
				"properties": map[string]any{
					"host": map[string]any{
						"type":        "string",
						"description": "Host ID or unique name returned by list_hosts.",
					},
					"path": map[string]any{
						"type":        "string",
						"description": "Remote file path to read.",
					},
					"start_line": map[string]any{
						"type":        "integer",
						"description": "1-based starting line number (default 1).",
					},
					"max_lines": map[string]any{
						"type":        "integer",
						"description": "Maximum number of lines to return (default 400).",
					},
				},
			},
		},
	)
	return tools
}

// ConfigSnippet returns a ready-to-paste stdio MCP client JSON configuration
// snippet pointing to execPath with --mcp-stdio.
func ConfigSnippet(execPath string) string {
	if strings.TrimSpace(execPath) == "" {
		execPath = "Finallyshell"
	}
	cfg := map[string]any{
		"mcpServers": map[string]any{
			"finallyshell": map[string]any{
				"command": execPath,
				"args":    []string{"--mcp-stdio"},
			},
		},
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(cfg)
	return strings.TrimSuffix(buf.String(), "\n")
}

// StdioCommand returns a shell-ready invocation string for CLI MCP clients
// (e.g. `claude mcp add finallyshell -- ...`).
func StdioCommand(execPath string) string {
	if strings.TrimSpace(execPath) == "" {
		execPath = "Finallyshell"
	}
	if strings.ContainsAny(execPath, " \t'\"\\") {
		return ShellQuote(execPath) + " --mcp-stdio"
	}
	return execPath + " --mcp-stdio"
}
