// Package mcp implements a local-only Model Context Protocol (MCP) server
// that lets AI agents inspect allowed saved servers, execute SSH commands
// (with built-in dangerous-command approval gating), and read remote files
// over SFTP without ever seeing credentials.
package mcp

import (
	"regexp"
	"strings"
)

// DangerMatch describes why a shell command was flagged as high-risk and
// requires explicit user confirmation before execution.
type DangerMatch struct {
	Rule   string
	Reason string
}

type dangerPattern struct {
	rule   string
	reason string
	re     *regexp.Regexp
}

var (
	// Multi-statement and pipe splitters (conservative: treats ; && || | newline as command boundaries).
	cmdSplitRe = regexp.MustCompile(`\s*(?:&&|\|\||;|\||\n)\s*`)
	// Leading env assignments (FOO=bar) or privilege wrappers (sudo, doas, env, command, exec, nohup).
	envAssignRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

	// Full-command patterns checked against the raw command text.
	rawDangerPatterns = []dangerPattern{
		{
			rule:   "fork_bomb",
			reason: "Fork bomb / resource exhaustion pattern",
			re:     regexp.MustCompile(`:\s*\(\s*\)\s*\{.*:\s*\|\s*:`),
		},
		{
			rule:   "pipe_to_shell",
			reason: "Piping remote script directly into a shell",
			re:     regexp.MustCompile(`(?i)\b(?:curl|wget)\b[^|\n]*\|\s*(?:sudo\s+)?(?:ba|z|da|a)?sh\b`),
		},
		{
			rule:   "device_write",
			reason: "Direct write to a raw block device",
			re:     regexp.MustCompile(`(?:>|of=)\s*/dev/(?:sd[a-z]|hd[a-z]|vd[a-z]|xvd[a-z]|nvme\d|mmcblk\d|disk\d)`),
		},
		{
			rule:   "critical_etc_write",
			reason: "Direct overwrite of critical system auth file",
			re:     regexp.MustCompile(`>\s*/etc/(?:passwd|shadow|sudoers|fstab)\b`),
		},
		{
			rule:   "db_destructive",
			reason: "Destructive database operation (DROP / TRUNCATE / FLUSH)",
			re:     regexp.MustCompile(`(?i)\b(?:drop\s+(?:database|schema|table)|truncate\s+table|flushall|flushdb)\b`),
		},
	}

	// Segment-level patterns checked on each command segment after stripping wrappers.
	segDangerPatterns = []dangerPattern{
		{
			rule:   "disk_format",
			reason: "Disk partitioning or filesystem formatting",
			re:     regexp.MustCompile(`^(?:mkfs(?:\.[a-z0-9]+)?|mke2fs|fdisk|sfdisk|gdisk|parted|wipefs|shred)\b`),
		},
		{
			rule:   "power_control",
			reason: "System shutdown or reboot",
			re:     regexp.MustCompile(`^(?:shutdown|reboot|poweroff|halt|(?:tel)?init\s+[06])\b`),
		},
		{
			rule:   "systemctl_disrupt",
			reason: "Stopping, disabling, masking, or rebooting via systemctl",
			re:     regexp.MustCompile(`^systemctl\s+(?:stop|disable|mask|poweroff|reboot|halt)\b`),
		},
		{
			rule:   "service_stop",
			reason: "Stopping a system service",
			re:     regexp.MustCompile(`^service\s+\S+\s+stop\b`),
		},
		{
			rule:   "firewall_modify",
			reason: "Flushing or disabling firewall rules",
			re:     regexp.MustCompile(`^(?:(?:ip6?tables)\s+(?:.*(?:-[FX]|--flush|--delete-chain))|ufw\s+(?:disable|reset)|nft\s+flush\b)`),
		},
		{
			rule:   "mass_kill",
			reason: "Force-killing processes across the system",
			re:     regexp.MustCompile(`^(?:killall\b|pkill\s+(?:-9|-KILL)\b|kill\s+(?:-9|-KILL)\s+(?:-1|1)\b)`),
		},
		{
			rule:   "container_destroy",
			reason: "Force-removing or pruning containers, volumes, or cluster resources",
			re:     regexp.MustCompile(`^(?:docker\s+(?:system\s+prune|volume\s+(?:rm|prune)|rm\s+.*-[a-zA-Z]*f|compose\s+down\s+.*-v)|kubectl\s+delete\b)`),
		},
	}
)

// CheckDangerous analyzes a shell command against built-in high-risk rules.
// Safe everyday inspection and maintenance commands return (DangerMatch{}, false).
func CheckDangerous(command string) (DangerMatch, bool) {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return DangerMatch{}, false
	}
	for _, p := range rawDangerPatterns {
		if p.re.MatchString(trimmed) {
			return DangerMatch{Rule: p.rule, Reason: p.reason}, true
		}
	}
	// Inspect each chained/piped segment, plus any inline subshell expressions.
	segments := cmdSplitRe.Split(trimmed, -1)
	for _, seg := range segments {
		if m, ok := checkSegment(seg); ok {
			return m, true
		}
	}
	// Also scan inside $(...) or backticks for hidden dangerous commands.
	for _, sub := range extractSubshells(trimmed) {
		if m, ok := CheckDangerous(sub); ok {
			return m, true
		}
	}
	return DangerMatch{}, false
}

func checkSegment(seg string) (DangerMatch, bool) {
	fields := tokenizeSimple(seg)
	if len(fields) == 0 {
		return DangerMatch{}, false
	}
	// Unwrap env assignments and common wrappers (sudo, doas, env, command, exec, nohup, timeout).
	i := 0
	for i < len(fields) {
		tok := fields[i]
		if envAssignRe.MatchString(tok) {
			i++
			continue
		}
		switch tok {
		case "sudo", "doas":
			i++
			for i < len(fields) && strings.HasPrefix(fields[i], "-") {
				flag := fields[i]
				i++
				// Flags taking a separate argument (e.g. sudo -u root).
				if (flag == "-u" || flag == "-g" || flag == "-C" || flag == "-p") && i < len(fields) {
					i++
				}
			}
		case "env", "command", "exec", "nohup":
			i++
			for i < len(fields) && strings.HasPrefix(fields[i], "-") {
				i++
			}
		case "timeout":
			i++
			for i < len(fields) && strings.HasPrefix(fields[i], "-") {
				i++
			}
			if i < len(fields) { // duration argument
				i++
			}
		default:
			goto doneUnwrap
		}
	}
doneUnwrap:
	if i >= len(fields) {
		return DangerMatch{}, false
	}
	args := fields[i:]
	cmd := baseCommand(args[0])
	rest := args[1:]
	normalized := cmd
	if len(rest) > 0 {
		normalized = cmd + " " + strings.Join(rest, " ")
	}

	// Shell -c wrapper (e.g. bash -c "rm -rf /tmp/x")
	if cmd == "sh" || cmd == "bash" || cmd == "zsh" || cmd == "dash" {
		for j := 0; j < len(rest)-1; j++ {
			if rest[j] == "-c" || rest[j] == "-lc" {
				if m, ok := CheckDangerous(rest[j+1]); ok {
					return m, true
				}
			}
		}
	}

	// Specific structured checks for rm, dd, chmod, chown.
	switch cmd {
	case "rm":
		if m, ok := checkRM(rest); ok {
			return m, true
		}
	case "dd":
		for _, a := range rest {
			if strings.HasPrefix(a, "of=/dev/") {
				return DangerMatch{Rule: "dd_device", Reason: "Writing raw data to a device with dd"}, true
			}
		}
	case "chmod":
		if m, ok := checkChmod(rest); ok {
			return m, true
		}
	case "chown":
		if m, ok := checkChown(rest); ok {
			return m, true
		}
	}

	for _, p := range segDangerPatterns {
		if p.re.MatchString(normalized) {
			return DangerMatch{Rule: p.rule, Reason: p.reason}, true
		}
	}
	return DangerMatch{}, false
}

func checkRM(args []string) (DangerMatch, bool) {
	recursive := false
	force := false
	var targets []string
	endFlags := false
	for _, a := range args {
		if !endFlags && a == "--" {
			endFlags = true
			continue
		}
		if !endFlags && strings.HasPrefix(a, "-") && len(a) > 1 {
			if strings.HasPrefix(a, "--") {
				switch a {
				case "--recursive":
					recursive = true
				case "--force":
					force = true
				case "--no-preserve-root":
					return DangerMatch{Rule: "rm_root", Reason: "rm with --no-preserve-root"}, true
				}
			} else {
				for _, ch := range a[1:] {
					switch ch {
					case 'r', 'R':
						recursive = true
					case 'f':
						force = true
					}
				}
			}
			continue
		}
		targets = append(targets, a)
	}
	for _, t := range targets {
		if isCriticalPath(t) {
			return DangerMatch{Rule: "rm_critical", Reason: "Deleting critical system path (" + t + ")"}, true
		}
	}
	if recursive && force {
		return DangerMatch{Rule: "rm_rf", Reason: "Recursive forced file deletion (rm -rf)"}, true
	}
	if recursive {
		return DangerMatch{Rule: "rm_recursive", Reason: "Recursive directory deletion (rm -r)"}, true
	}
	return DangerMatch{}, false
}

func checkChmod(args []string) (DangerMatch, bool) {
	recursive := false
	var pos []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			if a == "--recursive" || (!strings.HasPrefix(a, "--") && strings.ContainsRune(a[1:], 'R')) {
				recursive = true
			}
			continue
		}
		pos = append(pos, a)
	}
	if len(pos) < 2 {
		return DangerMatch{}, false
	}
	mode := pos[0]
	for _, target := range pos[1:] {
		if recursive && (isCriticalPath(target) || mode == "777" || mode == "000" || strings.HasSuffix(mode, "777")) {
			return DangerMatch{Rule: "chmod_recursive", Reason: "Recursive permission change (" + mode + " " + target + ")"}, true
		}
		if isCriticalPath(target) {
			return DangerMatch{Rule: "chmod_critical", Reason: "Changing permissions on critical path (" + target + ")"}, true
		}
	}
	return DangerMatch{}, false
}

func checkChown(args []string) (DangerMatch, bool) {
	recursive := false
	var pos []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			if a == "--recursive" || (!strings.HasPrefix(a, "--") && strings.ContainsRune(a[1:], 'R')) {
				recursive = true
			}
			continue
		}
		pos = append(pos, a)
	}
	if len(pos) < 2 {
		return DangerMatch{}, false
	}
	for _, target := range pos[1:] {
		if recursive && isCriticalPath(target) {
			return DangerMatch{Rule: "chown_recursive", Reason: "Recursive ownership change on system path (" + target + ")"}, true
		}
	}
	return DangerMatch{}, false
}

func isCriticalPath(p string) bool {
	p = strings.TrimSpace(p)
	if p == "/" || p == "/*" || p == "*" || p == "~" || p == "~/*" || p == "$HOME" {
		return true
	}
	cleaned := strings.TrimRight(p, "/")
	switch cleaned {
	case "", "/etc", "/bin", "/sbin", "/usr", "/var", "/lib", "/lib64", "/boot", "/root", "/home", "/sys", "/proc", "/dev", "/opt":
		return true
	}
	return false
}

func baseCommand(s string) string {
	if idx := strings.LastIndexByte(s, '/'); idx >= 0 {
		return s[idx+1:]
	}
	return s
}

// tokenizeSimple splits a command segment into shell-like tokens while
// preserving quoted strings (stripping outer quotes).
func tokenizeSimple(s string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	inTok := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if quote != 0 {
			if ch == '\\' && quote == '"' && i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
				continue
			}
			if ch == quote {
				quote = 0
				continue
			}
			cur.WriteByte(ch)
			continue
		}
		switch ch {
		case '\'', '"':
			quote = ch
			inTok = true
		case ' ', '\t', '\r', '\n':
			if inTok {
				out = append(out, cur.String())
				cur.Reset()
				inTok = false
			}
		case '\\':
			if i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
				inTok = true
			}
		default:
			cur.WriteByte(ch)
			inTok = true
		}
	}
	if inTok {
		out = append(out, cur.String())
	}
	return out
}

// extractSubshells pulls top-level $(...) and `...` snippets for recursive checking.
func extractSubshells(s string) []string {
	var subs []string
	for i := 0; i < len(s); i++ {
		if s[i] == '$' && i+1 < len(s) && s[i+1] == '(' {
			depth := 1
			start := i + 2
			j := start
			for j < len(s) && depth > 0 {
				if s[j] == '(' {
					depth++
				} else if s[j] == ')' {
					depth--
				}
				j++
			}
			if depth == 0 && j-1 > start {
				subs = append(subs, s[start:j-1])
				i = j - 1
			}
		} else if s[i] == '`' {
			start := i + 1
			if end := strings.IndexByte(s[start:], '`'); end > 0 {
				subs = append(subs, s[start:start+end])
				i = start + end
			}
		}
	}
	return subs
}
