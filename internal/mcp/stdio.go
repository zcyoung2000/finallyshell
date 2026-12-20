package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"
)

const offlineMessage = "Finallyshell is not running or MCP is disabled. Please open Finallyshell and enable MCP in Options › MCP."

// RunStdioBridge runs a newline-delimited JSON-RPC 2.0 MCP server on in/out
// that forwards live requests over a private local Unix Domain Socket to a
// running Finallyshell GUI instance.
//
// If Finallyshell is not running or MCP is currently disabled, initialize,
// ping, and tools/list still succeed cleanly so MCP clients do not crash at
// startup; tools/call returns an actionable message and automatically connects
// once Finallyshell enables MCP.
func RunStdioBridge(ctx context.Context, socketPath, version string, in io.Reader, out io.Writer) error {
	b := &stdioBridge{
		socketPath: socketPath,
		version:    version,
		out:        out,
		pending:    map[string]*pendingReq{},
	}
	b.cond = sync.NewCond(&b.mu)

	// Cancel-watcher: if ctx is canceled (e.g. SIGTERM/SIGINT), close the active
	// socket immediately so Finallyshell aborts any in-flight command or modal.
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		select {
		case <-ctx.Done():
			b.closeConn()
			b.mu.Lock()
			b.cond.Broadcast()
			b.mu.Unlock()
		case <-stopWatch:
		}
	}()

	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), MaxRequestBytes)

	for scanner.Scan() {
		if ctx.Err() != nil {
			break
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if err := b.handleLine(line); err != nil {
			b.closeConn()
			return err
		}
	}

	// Clean EOF on stdin: wait for any already-dispatched replies (e.g. single-shot
	// piped input) before closing the socket, unless ctx was canceled.
	b.mu.Lock()
	for len(b.pending) > 0 && ctx.Err() == nil {
		b.cond.Wait()
	}
	b.mu.Unlock()

	b.closeConn()
	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		return err
	}
	return nil
}

type pendingReq struct {
	id        json.RawMessage
	conn      net.Conn
	confirmed bool
	connDead  bool
}

type stdioBridge struct {
	socketPath string
	version    string
	out        io.Writer
	outMu      sync.Mutex

	mu      sync.Mutex
	cond    *sync.Cond
	conn    net.Conn
	pending map[string]*pendingReq
}

func (b *stdioBridge) writeOut(data []byte) error {
	b.outMu.Lock()
	defer b.outMu.Unlock()
	_, err := b.out.Write(data)
	return err
}

func (b *stdioBridge) writeJSONLine(v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	return b.writeOut(buf.Bytes())
}

func (b *stdioBridge) closeConn() {
	b.mu.Lock()
	c := b.conn
	b.conn = nil
	b.mu.Unlock()
	if c != nil {
		_ = c.Close()
	}
}

func (b *stdioBridge) ensureConn() (net.Conn, error) {
	b.mu.Lock()
	if b.conn != nil {
		c := b.conn
		b.mu.Unlock()
		return c, nil
	}
	b.mu.Unlock()

	c, err := net.DialTimeout("unix", b.socketPath, 1*time.Second)
	if err != nil {
		return nil, err
	}

	b.mu.Lock()
	if b.conn != nil {
		existing := b.conn
		b.mu.Unlock()
		_ = c.Close()
		return existing, nil
	}
	b.conn = c
	b.mu.Unlock()

	go b.readLoop(c)
	return c, nil
}

func (b *stdioBridge) readLoop(c net.Conn) {
	defer func() {
		_ = c.Close()
		b.mu.Lock()
		if b.conn == c {
			b.conn = nil
		}
		var lost []json.RawMessage
		for k, pr := range b.pending {
			if pr.conn != c {
				continue
			}
			if pr.confirmed {
				lost = append(lost, pr.id)
				delete(b.pending, k)
			} else {
				pr.connDead = true
			}
		}
		b.cond.Broadcast()
		b.mu.Unlock()

		for _, id := range lost {
			_ = b.writeJSONLine(rpcResponse{
				JSONRPC: "2.0",
				ID:      id,
				Error:   &rpcError{Code: errCodeInternal, Message: "Finallyshell MCP connection closed"},
			})
		}
	}()

	scanner := bufio.NewScanner(c)
	scanner.Buffer(make([]byte, 64*1024), MaxRequestBytes)
	for scanner.Scan() {
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			continue
		}
		outBytes := make([]byte, len(raw)+1)
		copy(outBytes, raw)
		outBytes[len(raw)] = '\n'
		_ = b.writeOut(outBytes)

		b.markCompleted(raw)
	}
}

func (b *stdioBridge) markCompleted(raw []byte) {
	var keys []string
	if bytes.HasPrefix(raw, []byte("[")) {
		var resps []struct {
			ID json.RawMessage `json:"id"`
		}
		if err := json.Unmarshal(raw, &resps); err == nil {
			for _, r := range resps {
				if k := normalizeID(r.ID); k != "" {
					keys = append(keys, k)
				}
			}
		}
	} else {
		var resp struct {
			ID json.RawMessage `json:"id"`
		}
		if err := json.Unmarshal(raw, &resp); err == nil {
			if k := normalizeID(resp.ID); k != "" {
				keys = append(keys, k)
			}
		}
	}
	if len(keys) == 0 {
		return
	}
	b.mu.Lock()
	for _, k := range keys {
		delete(b.pending, k)
	}
	if len(b.pending) == 0 {
		b.cond.Broadcast()
	}
	b.mu.Unlock()
}

func (b *stdioBridge) trackRequestIDs(c net.Conn, line string) []string {
	var ids []json.RawMessage
	if strings.HasPrefix(line, "[") {
		var reqs []rpcRequest
		if err := json.Unmarshal([]byte(line), &reqs); err == nil {
			for _, r := range reqs {
				if normalizeID(r.ID) != "" {
					ids = append(ids, r.ID)
				}
			}
		}
	} else {
		var req rpcRequest
		if err := json.Unmarshal([]byte(line), &req); err == nil {
			if normalizeID(req.ID) != "" {
				ids = append(ids, req.ID)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	keys := make([]string, 0, len(ids))
	b.mu.Lock()
	for _, id := range ids {
		k := normalizeID(id)
		b.pending[k] = &pendingReq{id: id, conn: c}
		keys = append(keys, k)
	}
	b.mu.Unlock()
	return keys
}

func (b *stdioBridge) confirmKeys(c net.Conn, keys []string) {
	if len(keys) == 0 {
		return
	}
	var lost []json.RawMessage
	b.mu.Lock()
	for _, k := range keys {
		pr := b.pending[k]
		if pr == nil || pr.conn != c {
			continue
		}
		if pr.connDead {
			lost = append(lost, pr.id)
			delete(b.pending, k)
		} else {
			pr.confirmed = true
		}
	}
	if len(b.pending) == 0 {
		b.cond.Broadcast()
	}
	b.mu.Unlock()
	for _, id := range lost {
		_ = b.writeJSONLine(rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &rpcError{Code: errCodeInternal, Message: "Finallyshell MCP connection closed"},
		})
	}
}

func (b *stdioBridge) untrackKeys(c net.Conn, keys []string) {
	if len(keys) == 0 {
		return
	}
	b.mu.Lock()
	for _, k := range keys {
		if pr := b.pending[k]; pr != nil && pr.conn == c {
			delete(b.pending, k)
		}
	}
	if len(b.pending) == 0 {
		b.cond.Broadcast()
	}
	b.mu.Unlock()
}

func (b *stdioBridge) handleLine(line string) error {
	payload := append([]byte(line), '\n')
	for attempt := 0; attempt < 2; attempt++ {
		c, err := b.ensureConn()
		if err != nil {
			break
		}
		keys := b.trackRequestIDs(c, line)
		if _, werr := c.Write(payload); werr == nil {
			b.confirmKeys(c, keys)
			return nil
		}
		b.untrackKeys(c, keys)
		b.closeConn()
	}
	return b.handleOffline(line)
}

func (b *stdioBridge) handleOffline(line string) error {
	if strings.HasPrefix(line, "[") {
		var batch []rpcRequest
		if err := json.Unmarshal([]byte(line), &batch); err != nil {
			return b.writeJSONLine(rpcResponse{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: errCodeParse, Message: "invalid JSON batch: " + err.Error()},
			})
		}
		var resps []rpcResponse
		for _, req := range batch {
			if resp, ok := b.offlineDispatch(req); ok {
				resps = append(resps, resp)
			}
		}
		if len(resps) > 0 {
			return b.writeJSONLine(resps)
		}
		return nil
	}

	var req rpcRequest
	if err := json.Unmarshal([]byte(line), &req); err != nil {
		return b.writeJSONLine(rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: errCodeParse, Message: "invalid JSON: " + err.Error()},
		})
	}
	if resp, ok := b.offlineDispatch(req); ok {
		return b.writeJSONLine(resp)
	}
	return nil
}

func (b *stdioBridge) offlineDispatch(req rpcRequest) (rpcResponse, bool) {
	isNotification := normalizeID(req.ID) == ""
	switch req.Method {
	case "initialize":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  initializeResult(b.version, req.Params),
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
			Result:  map[string]any{"tools": toolDefinitions()},
		}, !isNotification
	case "tools/call":
		if isNotification {
			return rpcResponse{}, false
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  errorToolResult(offlineMessage),
		}, true
	default:
		if isNotification {
			return rpcResponse{}, false
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: errCodeInternal, Message: fmt.Sprintf("%s (method %s)", offlineMessage, req.Method)},
		}, true
	}
}
