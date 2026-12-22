package mcp

import (
	"fmt"
	"strings"
)

// DangerRuleDeleteHostPermanent identifies an ApprovalRequest triggered by
// permanent host deletion (delete_host with permanent=true).
const DangerRuleDeleteHostPermanent = "delete_host_permanent"

// ProxyInfo is the sanitized proxy configuration returned by get_host,
// create_host, update_host, and restore_host. Passwords are never included.
type ProxyInfo struct {
	Kind         string `json:"kind"`
	Addr         string `json:"addr,omitempty"`
	Port         int    `json:"port,omitempty"`
	User         string `json:"user,omitempty"`
	JumpHostID   string `json:"jump_host_id,omitempty"`
	JumpHostName string `json:"jump_host_name,omitempty"`
}

// TunnelInfo is a port-forwarding entry returned in HostDetail.
type TunnelInfo struct {
	Kind       string `json:"kind"`
	ListenHost string `json:"listen_host,omitempty"`
	ListenPort int    `json:"listen_port"`
	TargetHost string `json:"target_host,omitempty"`
	TargetPort int    `json:"target_port,omitempty"`
	Enabled    bool   `json:"enabled"`
}

// HostDetail is the complete sanitized configuration of one saved SSH host.
// Passwords, key passphrases, proxy passwords, and private key contents are
// never returned.
type HostDetail struct {
	HostInfo
	FolderID         string       `json:"folder_id,omitempty"`
	KeyID            string       `json:"key_id,omitempty"`
	KeyName          string       `json:"key_name,omitempty"`
	KeyPath          string       `json:"key_path,omitempty"`
	KeyFingerprint   string       `json:"key_fingerprint,omitempty"`
	RememberPassword bool         `json:"remember_password"`
	Monitor          bool         `json:"monitor"`
	TermType         string       `json:"term_type,omitempty"`
	Encoding         string       `json:"encoding,omitempty"`
	Backspace        string       `json:"backspace,omitempty"`
	Delete           string       `json:"delete,omitempty"`
	Proxy            *ProxyInfo   `json:"proxy,omitempty"`
	Tunnels          []TunnelInfo `json:"tunnels,omitempty"`
	JumpDependents   []string     `json:"jump_dependents,omitempty"`
	CreatedAt        string       `json:"created_at,omitempty"`
	LastConnectedAt  string       `json:"last_connected_at,omitempty"`
}

// FolderInfo describes a host folder for list_folders.
type FolderInfo struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	ParentID  string `json:"parent_id,omitempty"`
	Path      string `json:"path"`
	HostCount int    `json:"host_count"`
}

// KeyInfo is the non-secret metadata of a managed key in the Key Manager.
type KeyInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Type        string `json:"type"`
	Bits        int    `json:"bits,omitempty"`
	Fingerprint string `json:"fingerprint"`
	Encrypted   bool   `json:"encrypted"`
}

// ProxyInput configures a host's proxy or jump host in create_host/update_host.
// Password is write-only and never returned or recorded in audit logs.
type ProxyInput struct {
	Kind     string  `json:"kind"`
	Addr     string  `json:"addr,omitempty"`
	Port     int     `json:"port,omitempty"`
	User     string  `json:"user,omitempty"`
	Password *string `json:"password,omitempty"`
	JumpHost string  `json:"jump_host,omitempty"`
}

// TunnelInput configures one SSH port-forwarding rule in create_host/update_host.
type TunnelInput struct {
	Kind       string `json:"kind"`
	ListenHost string `json:"listen_host,omitempty"`
	ListenPort int    `json:"listen_port"`
	TargetHost string `json:"target_host,omitempty"`
	TargetPort int    `json:"target_port,omitempty"`
	Enabled    *bool  `json:"enabled,omitempty"`
}

// CreateHostRequest is the payload for the create_host MCP tool.
type CreateHostRequest struct {
	Name             string        `json:"name,omitempty"`
	Addr             string        `json:"addr"`
	Port             int           `json:"port,omitempty"`
	User             string        `json:"user"`
	Auth             string        `json:"auth,omitempty"`
	Password         string        `json:"password,omitempty"`
	KeyID            string        `json:"key_id,omitempty"`
	KeyPath          string        `json:"key_path,omitempty"`
	Passphrase       string        `json:"passphrase,omitempty"`
	RememberPassword *bool         `json:"remember_password,omitempty"`
	Folder           string        `json:"folder,omitempty"`
	CreateFolder     bool          `json:"create_folder,omitempty"`
	Notes            string        `json:"notes,omitempty"`
	Monitor          *bool         `json:"monitor,omitempty"`
	TermType         string        `json:"term_type,omitempty"`
	Encoding         string        `json:"encoding,omitempty"`
	Backspace        string        `json:"backspace,omitempty"`
	Delete           string        `json:"delete,omitempty"`
	Proxy            *ProxyInput   `json:"proxy,omitempty"`
	Tunnels          []TunnelInput `json:"tunnels,omitempty"`
}

// UpdateHostRequest is the partial-update payload for the update_host MCP tool.
// Omitted pointer fields preserve existing values.
type UpdateHostRequest struct {
	Host             string         `json:"host"`
	Name             *string        `json:"name,omitempty"`
	Addr             *string        `json:"addr,omitempty"`
	Port             *int           `json:"port,omitempty"`
	User             *string        `json:"user,omitempty"`
	Auth             *string        `json:"auth,omitempty"`
	Password         *string        `json:"password,omitempty"`
	KeyID            *string        `json:"key_id,omitempty"`
	KeyPath          *string        `json:"key_path,omitempty"`
	Passphrase       *string        `json:"passphrase,omitempty"`
	RememberPassword *bool          `json:"remember_password,omitempty"`
	Folder           *string        `json:"folder,omitempty"`
	CreateFolder     bool           `json:"create_folder,omitempty"`
	Notes            *string        `json:"notes,omitempty"`
	Monitor          *bool          `json:"monitor,omitempty"`
	TermType         *string        `json:"term_type,omitempty"`
	Encoding         *string        `json:"encoding,omitempty"`
	Backspace        *string        `json:"backspace,omitempty"`
	Delete           *string        `json:"delete,omitempty"`
	Proxy            *ProxyInput    `json:"proxy,omitempty"`
	Tunnels          *[]TunnelInput `json:"tunnels,omitempty"`
}

// DeleteHostResult is returned by the delete_host MCP tool.
type DeleteHostResult struct {
	HostID         string   `json:"host_id"`
	Name           string   `json:"name"`
	Target         string   `json:"target"`
	Permanent      bool     `json:"permanent"`
	Deleted        bool     `json:"deleted"`
	Restorable     bool     `json:"restorable"`
	JumpDependents []string `json:"jump_dependents,omitempty"`
}

// sanitizeCreateAuditDetail builds a non-secret summary for the audit log.
func sanitizeCreateAuditDetail(req CreateHostRequest) string {
	addr := strings.TrimSpace(req.Addr)
	user := strings.TrimSpace(req.User)
	port := req.Port
	if port == 0 {
		port = 22
	}
	target := fmt.Sprintf("%s@%s:%d", user, addr, port)
	if name := strings.TrimSpace(req.Name); name != "" && name != addr {
		return fmt.Sprintf("%s (%s)", name, target)
	}
	return target
}

// sanitizeUpdateAuditDetail lists changed field names without ever logging
// secret values.
func sanitizeUpdateAuditDetail(req UpdateHostRequest) string {
	var fields []string
	if req.Name != nil {
		fields = append(fields, "name")
	}
	if req.Addr != nil {
		fields = append(fields, "addr")
	}
	if req.Port != nil {
		fields = append(fields, "port")
	}
	if req.User != nil {
		fields = append(fields, "user")
	}
	if req.Auth != nil {
		fields = append(fields, "auth")
	}
	if req.Password != nil {
		fields = append(fields, "password")
	}
	if req.KeyID != nil {
		fields = append(fields, "key_id")
	}
	if req.KeyPath != nil {
		fields = append(fields, "key_path")
	}
	if req.Passphrase != nil {
		fields = append(fields, "passphrase")
	}
	if req.RememberPassword != nil {
		fields = append(fields, "remember_password")
	}
	if req.Folder != nil {
		fields = append(fields, "folder")
	}
	if req.Notes != nil {
		fields = append(fields, "notes")
	}
	if req.Monitor != nil {
		fields = append(fields, "monitor")
	}
	if req.TermType != nil {
		fields = append(fields, "term_type")
	}
	if req.Encoding != nil {
		fields = append(fields, "encoding")
	}
	if req.Backspace != nil {
		fields = append(fields, "backspace")
	}
	if req.Delete != nil {
		fields = append(fields, "delete")
	}
	if req.Proxy != nil {
		fields = append(fields, "proxy")
	}
	if req.Tunnels != nil {
		fields = append(fields, "tunnels")
	}
	if len(fields) == 0 {
		return "no fields changed"
	}
	return "fields: " + strings.Join(fields, ", ")
}

func proxyInputSchema() map[string]any {
	return map[string]any{
		"type":        "object",
		"description": "Proxy or jump host configuration. Set kind to \"none\" or \"\" to connect directly.",
		"properties": map[string]any{
			"kind": map[string]any{
				"type":        "string",
				"enum":        []string{"", "none", "socks5", "http", "jump"},
				"description": "Proxy kind: \"none\"/\"\" for direct, \"socks5\", \"http\", or \"jump\" (SSH jump host).",
			},
			"addr": map[string]any{
				"type":        "string",
				"description": "Proxy hostname or IP (required for socks5/http).",
			},
			"port": map[string]any{
				"type":        "integer",
				"description": "Proxy port 1-65535 (defaults to 1080 for socks5, 8080 for http).",
			},
			"user": map[string]any{
				"type":        "string",
				"description": "Optional proxy username (socks5/http).",
			},
			"password": map[string]any{
				"type":        "string",
				"description": "Optional write-only proxy password (socks5/http). Omitting on update preserves the existing password; empty string clears it.",
			},
			"jump_host": map[string]any{
				"type":        "string",
				"description": "Jump host ID or unique name among MCP-accessible hosts (required when kind is \"jump\").",
			},
		},
	}
}

func tunnelsInputSchema() map[string]any {
	return map[string]any{
		"type":        "array",
		"description": "SSH port forwarding rules (local -L, remote -R, dynamic -D).",
		"items": map[string]any{
			"type":     "object",
			"required": []string{"kind", "listen_port"},
			"properties": map[string]any{
				"kind": map[string]any{
					"type":        "string",
					"enum":        []string{"local", "remote", "dynamic"},
					"description": "Forwarding direction: local (-L), remote (-R), or dynamic SOCKS5 (-D).",
				},
				"listen_host": map[string]any{
					"type":        "string",
					"description": "Listen address (default 127.0.0.1). For remote tunnels, must be empty, localhost, or an IP address.",
				},
				"listen_port": map[string]any{
					"type":        "integer",
					"description": "Listen port (1-65535).",
				},
				"target_host": map[string]any{
					"type":        "string",
					"description": "Target host (required for local/remote; omitted for dynamic).",
				},
				"target_port": map[string]any{
					"type":        "integer",
					"description": "Target port 1-65535 (required for local/remote; omitted for dynamic).",
				},
				"enabled": map[string]any{
					"type":        "boolean",
					"description": "Whether the tunnel starts automatically with the session (default true).",
				},
			},
		},
	}
}

func hostCRUDToolDefinitions() []map[string]any {
	encodings := []string{"", "utf-8", "gbk", "gb18030", "big5", "shift_jis", "euc-jp", "euc-kr", "iso-8859-1", "windows-1252"}
	return []map[string]any{
		{
			"name":        "get_host",
			"description": "Get the complete sanitized configuration of one saved SSH host (including proxy, tunnels, terminal options, and folder/key metadata; passwords and private keys are never exposed).",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"host"},
				"properties": map[string]any{
					"host": map[string]any{
						"type":        "string",
						"description": "Host ID or unique name returned by list_hosts.",
					},
					"include_deleted": map[string]any{
						"type":        "boolean",
						"description": "When true, also allow looking up a soft-deleted host (default false).",
					},
				},
			},
		},
		{
			"name":        "create_host",
			"description": "Create and save a new SSH remote host in Finallyshell. Credentials (password, passphrase, proxy password) are write-only and stored in the OS credential store (or memory when remember_password is false); they are never returned.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"addr", "user"},
				"properties": map[string]any{
					"name": map[string]any{
						"type":        "string",
						"description": "Optional display name (defaults to addr in UI).",
					},
					"addr": map[string]any{
						"type":        "string",
						"description": "Remote hostname or IP address.",
					},
					"port": map[string]any{
						"type":        "integer",
						"description": "SSH port 1-65535 (default 22).",
					},
					"user": map[string]any{
						"type":        "string",
						"description": "SSH login username.",
					},
					"auth": map[string]any{
						"type":        "string",
						"enum":        []string{"password", "key", "agent"},
						"description": "Authentication method. Defaults to \"key\" if key_id or key_path is given, otherwise \"password\".",
					},
					"password": map[string]any{
						"type":        "string",
						"description": "Optional write-only SSH password (when auth is \"password\").",
					},
					"key_id": map[string]any{
						"type":        "string",
						"description": "Managed SSH key ID or unique name from list_keys (when auth is \"key\"). Mutually exclusive with key_path.",
					},
					"key_path": map[string]any{
						"type":        "string",
						"description": "Local private key file path, e.g. ~/.ssh/id_ed25519 (when auth is \"key\"). Mutually exclusive with key_id.",
					},
					"passphrase": map[string]any{
						"type":        "string",
						"description": "Optional write-only passphrase for key_path.",
					},
					"remember_password": map[string]any{
						"type":        "boolean",
						"description": "Save password/passphrase/proxy password in the OS credential store (default true). When false, keeps them in memory for this run only.",
					},
					"folder": map[string]any{
						"type":        "string",
						"description": "Optional folder ID, path (e.g. \"Prod / DB\"), or unique folder name. Omit or use \"\" for top level.",
					},
					"create_folder": map[string]any{
						"type":        "boolean",
						"description": "When true, create missing folders along the folder path (default false).",
					},
					"notes": map[string]any{
						"type":        "string",
						"description": "Optional notes or description for this host.",
					},
					"monitor": map[string]any{
						"type":        "boolean",
						"description": "Enable background server monitor exec channel (default true).",
					},
					"term_type": map[string]any{
						"type":        "string",
						"description": "Optional TERM value (default \"xterm-256color\").",
					},
					"encoding": map[string]any{
						"type":        "string",
						"enum":        encodings,
						"description": "Optional terminal character encoding (empty string uses global setting).",
					},
					"backspace": map[string]any{
						"type":        "string",
						"enum":        []string{"", "del", "ctrl-h"},
						"description": "Optional Backspace key behavior (empty string uses global setting).",
					},
					"delete": map[string]any{
						"type":        "string",
						"enum":        []string{"", "vt220", "del", "ctrl-h"},
						"description": "Optional Delete key behavior (empty string uses global setting).",
					},
					"proxy":   proxyInputSchema(),
					"tunnels": tunnelsInputSchema(),
				},
			},
		},
		{
			"name":        "update_host",
			"description": "Partially update an existing saved SSH host in Finallyshell. Omitted fields remain unchanged; omitted credentials preserve existing saved secrets. Pass empty string to clear optional fields like name, notes, folder, or password.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"host"},
				"properties": map[string]any{
					"host": map[string]any{
						"type":        "string",
						"description": "Target host ID or unique name returned by list_hosts.",
					},
					"name": map[string]any{
						"type":        "string",
						"description": "New display name (empty string clears custom name).",
					},
					"addr": map[string]any{
						"type":        "string",
						"description": "New hostname or IP address.",
					},
					"port": map[string]any{
						"type":        "integer",
						"description": "New SSH port (1-65535).",
					},
					"user": map[string]any{
						"type":        "string",
						"description": "New SSH username.",
					},
					"auth": map[string]any{
						"type":        "string",
						"enum":        []string{"password", "key", "agent"},
						"description": "New authentication method.",
					},
					"password": map[string]any{
						"type":        "string",
						"description": "New write-only SSH password (omit to keep existing; empty string clears saved password).",
					},
					"key_id": map[string]any{
						"type":        "string",
						"description": "Switch to a managed SSH key by ID or unique name from list_keys (clears key_path).",
					},
					"key_path": map[string]any{
						"type":        "string",
						"description": "Switch to a local private key file path (clears key_id).",
					},
					"passphrase": map[string]any{
						"type":        "string",
						"description": "New write-only key file passphrase (omit to keep existing; empty string clears saved passphrase).",
					},
					"remember_password": map[string]any{
						"type":        "boolean",
						"description": "Whether to persist credentials in the OS credential store.",
					},
					"folder": map[string]any{
						"type":        "string",
						"description": "Move host to folder ID, path (e.g. \"Prod / DB\"), unique folder name, or \"\" for top level.",
					},
					"create_folder": map[string]any{
						"type":        "boolean",
						"description": "When true, create missing folders along the folder path (default false).",
					},
					"notes": map[string]any{
						"type":        "string",
						"description": "New notes text (empty string clears notes).",
					},
					"monitor": map[string]any{
						"type":        "boolean",
						"description": "Enable or disable background server monitor exec channel.",
					},
					"term_type": map[string]any{
						"type":        "string",
						"description": "New TERM value (empty string resets to default).",
					},
					"encoding": map[string]any{
						"type":        "string",
						"enum":        encodings,
						"description": "New terminal encoding (empty string resets to global setting).",
					},
					"backspace": map[string]any{
						"type":        "string",
						"enum":        []string{"", "del", "ctrl-h"},
						"description": "New Backspace key behavior (empty string resets to global setting).",
					},
					"delete": map[string]any{
						"type":        "string",
						"enum":        []string{"", "vt220", "del", "ctrl-h"},
						"description": "New Delete key behavior (empty string resets to global setting).",
					},
					"proxy":   proxyInputSchema(),
					"tunnels": tunnelsInputSchema(),
				},
			},
		},
		{
			"name":        "delete_host",
			"description": "Delete a saved SSH host. Defaults to soft-delete (moves the host to Deleted Hosts where it can be restored via restore_host or Connection Manager). Setting permanent=true permanently deletes the host and its stored credentials after interactive user approval in Finallyshell.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"host"},
				"properties": map[string]any{
					"host": map[string]any{
						"type":        "string",
						"description": "Host ID or unique name to delete.",
					},
					"permanent": map[string]any{
						"type":        "boolean",
						"description": "When true, permanently delete the host, stored credentials, and command history (requires interactive approval in Finallyshell). Default false (soft-delete).",
					},
				},
			},
		},
		{
			"name":        "restore_host",
			"description": "Restore a previously soft-deleted SSH host back to active hosts.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"host"},
				"properties": map[string]any{
					"host": map[string]any{
						"type":        "string",
						"description": "Soft-deleted host ID or unique name (find via list_hosts with include_deleted=true).",
					},
				},
			},
		},
		{
			"name":        "list_folders",
			"description": "List saved host folders (including empty folders) with IDs, hierarchy paths, and counts of accessible hosts.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{
						"type":        "string",
						"description": "Optional substring filter matching folder name or path.",
					},
				},
			},
		},
		{
			"name":        "list_keys",
			"description": "List managed SSH keys in Finallyshell's Key Manager (metadata only; private keys and passphrases are never exposed). Use the returned id or name in create_host/update_host.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{
						"type":        "string",
						"description": "Optional substring filter matching key name, type, or fingerprint.",
					},
				},
			},
		},
	}
}
