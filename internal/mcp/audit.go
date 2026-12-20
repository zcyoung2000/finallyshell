package mcp

import (
	"context"
	"slices"
	"sync"
	"time"
)

// AuditStatus describes the outcome of an MCP tool call.
type AuditStatus string

const (
	AuditRunning AuditStatus = "running"
	AuditOK      AuditStatus = "ok"
	AuditError   AuditStatus = "error"
	AuditDenied  AuditStatus = "denied"
)

// AuditEntry records a single MCP tool invocation for the Settings UI.
type AuditEntry struct {
	ID         int64
	Time       time.Time
	Tool       string
	HostName   string
	Detail     string
	Status     AuditStatus
	ExitCode   int
	HasExit    bool
	DurationMs int64
	Dangerous  bool
	Error      string
}

const maxAuditEntries = 50

// AuditLog keeps the most recent MCP tool invocations and tracks active
// cancellable operations so the user can abort running commands at any time.
type AuditLog struct {
	mu       sync.Mutex
	nextID   int64
	entries  []AuditEntry
	active   map[int64]context.CancelFunc
	onChange func()
}

// NewAuditLog creates a new audit log calling onChange whenever entries change.
func NewAuditLog(onChange func()) *AuditLog {
	return &AuditLog{
		active:   map[int64]context.CancelFunc{},
		onChange: onChange,
	}
}

// Start adds a running entry and registers cancel for aborting it.
func (l *AuditLog) Start(tool, hostName, detail string, dangerous bool, cancel context.CancelFunc) int64 {
	l.mu.Lock()
	l.nextID++
	id := l.nextID
	entry := AuditEntry{
		ID:        id,
		Time:      time.Now(),
		Tool:      tool,
		HostName:  hostName,
		Detail:    detail,
		Status:    AuditRunning,
		Dangerous: dangerous,
	}
	l.entries = append([]AuditEntry{entry}, l.entries...)
	if len(l.entries) > maxAuditEntries {
		l.entries = l.entries[:maxAuditEntries]
	}
	if cancel != nil {
		l.active[id] = cancel
	}
	cb := l.onChange
	l.mu.Unlock()
	if cb != nil {
		cb()
	}
	return id
}

// Finish updates the entry's final status, host, exit code, and duration.
func (l *AuditLog) Finish(id int64, status AuditStatus, hostName string, exitCode int, hasExit bool, errMsg string) {
	l.mu.Lock()
	delete(l.active, id)
	for i := range l.entries {
		if l.entries[i].ID == id {
			l.entries[i].Status = status
			if hostName != "" {
				l.entries[i].HostName = hostName
			}
			l.entries[i].ExitCode = exitCode
			l.entries[i].HasExit = hasExit
			l.entries[i].DurationMs = time.Since(l.entries[i].Time).Milliseconds()
			l.entries[i].Error = errMsg
			break
		}
	}
	cb := l.onChange
	l.mu.Unlock()
	if cb != nil {
		cb()
	}
}

// Entries returns a newest-first snapshot of recent calls.
func (l *AuditLog) Entries() []AuditEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.entries)
}

// ActiveCount reports how many MCP tool calls are currently running.
func (l *AuditLog) ActiveCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.active)
}

// CancelAll aborts every currently running MCP command.
func (l *AuditLog) CancelAll() int {
	l.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(l.active))
	for _, fn := range l.active {
		cancels = append(cancels, fn)
	}
	l.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
	return len(cancels)
}

// Clear removes finished entries from the audit history.
func (l *AuditLog) Clear() {
	l.mu.Lock()
	kept := l.entries[:0]
	for _, e := range l.entries {
		if e.Status == AuditRunning {
			kept = append(kept, e)
		}
	}
	l.entries = slices.Clone(kept)
	cb := l.onChange
	l.mu.Unlock()
	if cb != nil {
		cb()
	}
}
