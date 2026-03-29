package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

// ── Data model ─────────���──────────────────────────────────────────────────

type AgentSession struct {
	Tool       string            `json:"tool"`
	PID        int               `json:"pid"`
	SessionID  string            `json:"session_id"`
	CWD        string            `json:"cwd"`
	Title      string            `json:"title"`
	StartedAt  *time.Time        `json:"started_at"`
	Entrypoint string            `json:"entrypoint"`
	Model      string            `json:"model"`
	State      string            `json:"state"`
	Port       int               `json:"port,omitempty"`
	Extra      map[string]string `json:"extra,omitempty"`
}

func (s *AgentSession) ShortID() string {
	if s.SessionID != "" && len(s.SessionID) >= 8 {
		return s.SessionID[:8]
	}
	return strconv.Itoa(s.PID)
}

func (s *AgentSession) ProjectName() string {
	if s.CWD == "" || s.CWD == "/" || s.CWD == "?" {
		return s.CWD
	}
	return filepath.Base(s.CWD)
}

func (s *AgentSession) Age() string {
	if s.StartedAt == nil {
		return "?"
	}
	d := time.Since(*s.StartedAt)
	secs := int(d.Seconds())
	if secs < 60 {
		return fmt.Sprintf("%ds", secs)
	} else if secs < 3600 {
		return fmt.Sprintf("%dm", secs/60)
	} else if secs < 86400 {
		return fmt.Sprintf("%dh%dm", secs/3600, (secs%3600)/60)
	}
	return fmt.Sprintf("%dd%dh", secs/86400, (secs%86400)/3600)
}

// ── Colors ─────────────────────────────────────��──────────────────────────

var isTTY = isTerminal()

func isTerminal() bool {
	fi, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

const (
	reset = "\033[0m"
	bold  = "\033[1m"
	dim   = "\033[2m"
)

var toolColors = map[string]string{
	"claude":   "\033[38;5;208m",
	"codex":    "\033[38;5;40m",
	"opencode": "\033[38;5;39m",
}

var stateColors = map[string]string{
	"running": "\033[32m",
	"dead":    "\033[31m",
	"idle":    "\033[33m",
	"infra":   "\033[90m",
	"thread":  "\033[90m",
}

func c(text, color string) string {
	if !isTTY {
		return text
	}
	return color + text + reset
}

// ── Process helpers ─────────────���─────────────────────────────────────────

type psLine struct {
	PID     int
	Started *time.Time
	TTY     string
	Cmd     string
}

func getPSLines() []psLine {
	out, err := exec.Command("ps", "-eo", "pid,lstart,tty,command").Output()
	if err != nil {
		return nil
	}
	lines := strings.Split(string(out), "\n")
	var results []psLine
	for _, line := range lines[1:] {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// Split all whitespace, collect non-empty tokens
		fields := strings.Fields(line)
		// Need at least: pid(1) + lstart(5) + tty(1) + cmd(1) = 8
		if len(fields) < 8 {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil {
			continue
		}
		// lstart: "Thu Mar 27 15:30:00 2026" (5 tokens: fields[1:6])
		lstart := strings.Join(fields[1:6], " ")
		tty := fields[6]
		// Command: everything after the TTY field in the original line
		// Find position of TTY in original line after the year field
		cmd := extractCmd(line, fields)

		var started *time.Time
		t, err := time.Parse("Mon Jan 2 15:04:05 2006", lstart)
		if err == nil {
			started = &t
		}
		results = append(results, psLine{PID: pid, Started: started, TTY: tty, Cmd: cmd})
	}
	return results
}

// extractCmd finds the command portion of a ps output line.
// We locate the year (fields[5]) then the TTY (fields[6]) in the original line,
// and take everything after the TTY.
func extractCmd(line string, fields []string) string {
	// Strategy: find the 6th field (year like "2026") then find the TTY after it
	year := fields[5]
	tty := fields[6]

	// Find year position
	yearIdx := strings.Index(line, year)
	if yearIdx < 0 {
		return strings.Join(fields[7:], " ")
	}
	rest := line[yearIdx+len(year):]

	// Find TTY in remainder
	ttyIdx := strings.Index(rest, tty)
	if ttyIdx < 0 {
		return strings.Join(fields[7:], " ")
	}
	cmd := rest[ttyIdx+len(tty):]
	return strings.TrimSpace(cmd)
}

// batchCWD resolves CWD for many PIDs in one lsof call.
// Returns map[pid]cwd.
func batchCWD(pids []int) map[int]string {
	result := make(map[int]string)
	if len(pids) == 0 {
		return result
	}

	if runtime.GOOS == "linux" {
		for _, pid := range pids {
			link, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pid))
			if err == nil {
				result[pid] = link
			}
		}
		return result
	}

	// macOS: single lsof call with comma-separated PIDs
	// lsof -a -d cwd -Fn -p "pid1,pid2,pid3,..."
	pidStrs := make([]string, len(pids))
	for i, p := range pids {
		pidStrs[i] = strconv.Itoa(p)
	}
	pidArg := strings.Join(pidStrs, ",")
	out, err := exec.Command("lsof", "-a", "-d", "cwd", "-Fn", "-p", pidArg).Output()
	if err != nil {
		return result
	}

	// Parse lsof output: alternates "p<pid>" and "n<path>" lines
	var curPID int
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "p") {
			pid, err := strconv.Atoi(line[1:])
			if err == nil {
				curPID = pid
			}
		} else if strings.HasPrefix(line, "n/") && curPID > 0 {
			result[curPID] = line[1:]
		}
	}
	return result
}

// getCWD resolves CWD for a single PID (fallback, prefer batchCWD).
func getCWD(pid int) string {
	m := batchCWD([]int{pid})
	return m[pid]
}

func pidAlive(pid int) bool {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = proc.Signal(syscall.Signal(0))
	return err == nil
}

func homeDir() string {
	h, _ := os.UserHomeDir()
	return h
}

// loadClaudeTitles finds ai-title for specific session IDs only.
// Searches only matching JSONL files instead of scanning all 1000+.
func loadClaudeTitles(sessionIDs []string) map[string]string {
	titles := map[string]string{}
	if len(sessionIDs) == 0 {
		return titles
	}

	wanted := map[string]bool{}
	for _, id := range sessionIDs {
		wanted[id] = true
	}

	projectsDir := filepath.Join(homeDir(), ".claude", "projects")
	projEntries, err := os.ReadDir(projectsDir)
	if err != nil {
		return titles
	}

	for _, pe := range projEntries {
		if !pe.IsDir() {
			continue
		}
		dir := filepath.Join(projectsDir, pe.Name())
		files, _ := os.ReadDir(dir)
		for _, f := range files {
			if !strings.HasSuffix(f.Name(), ".jsonl") {
				continue
			}
			sid := strings.TrimSuffix(f.Name(), ".jsonl")
			if !wanted[sid] {
				continue
			}
			fp := filepath.Join(dir, f.Name())

			// Read first 16KB — ai-title is usually in first 1-4KB
			file, err := os.Open(fp)
			if err != nil {
				continue
			}
			buf := make([]byte, 16384)
			n, _ := file.Read(buf)
			file.Close()
			if n == 0 {
				continue
			}

			found := false
			var firstUserMsg string
			for _, line := range strings.Split(string(buf[:n]), "\n") {
				if strings.Contains(line, `"ai-title"`) {
					var entry struct {
						Type      string `json:"type"`
						SessionID string `json:"sessionId"`
						AITitle   string `json:"aiTitle"`
					}
					if json.Unmarshal([]byte(line), &entry) == nil && entry.Type == "ai-title" {
						if entry.SessionID != "" {
							titles[entry.SessionID] = entry.AITitle
						} else {
							titles[sid] = entry.AITitle
						}
						found = true
						break
					}
				}
				// Fallback: extract first user message as pseudo-title
				if firstUserMsg == "" && strings.Contains(line, `"role":"user"`) {
					var msg struct {
						Type    string `json:"type"`
						Message struct {
							Role    string `json:"role"`
							Content json.RawMessage `json:"content"`
						} `json:"message"`
					}
					if json.Unmarshal([]byte(line), &msg) == nil && msg.Message.Role == "user" {
						// Content can be string or array
						var text string
						if err := json.Unmarshal(msg.Message.Content, &text); err == nil {
							firstUserMsg = text
						} else {
							var blocks []struct {
								Type string `json:"type"`
								Text string `json:"text"`
							}
							if json.Unmarshal(msg.Message.Content, &blocks) == nil {
								for _, b := range blocks {
									if b.Type == "text" && b.Text != "" {
										firstUserMsg = b.Text
										break
									}
								}
							}
						}
					}
				}
			}

			if !found && firstUserMsg != "" {
				// Truncate to reasonable length
				if len(firstUserMsg) > 60 {
					firstUserMsg = firstUserMsg[:57] + "..."
				}
				titles[sid] = firstUserMsg
			}

			delete(wanted, sid)
			if len(wanted) == 0 {
				return titles
			}
		}
	}
	return titles
}

// ── Claude discovery ────────────���─────────────────────────────────────────

var resumeRe = regexp.MustCompile(`--resume\s+([0-9a-f-]+)`)
var modelRe = regexp.MustCompile(`--model\s+(\S+)`)
var permRe = regexp.MustCompile(`--permission-mode\s+(\S+)`)

type claudeSessionFile struct {
	PID        int    `json:"pid"`
	SessionID  string `json:"sessionId"`
	CWD        string `json:"cwd"`
	StartedAt  int64  `json:"startedAt"`
	Kind       string `json:"kind"`
	Entrypoint string `json:"entrypoint"`
}

func discoverClaude(psLines []psLine) []AgentSession {
	var sessions []AgentSession

	// Find claude processes
	claudeProcs := map[int]psLine{}
	for _, p := range psLines {
		cmd := p.Cmd
		isClaude := false
		if cmd == "claude" || strings.HasPrefix(cmd, "claude ") {
			isClaude = true
		} else if strings.Contains(cmd, "/claude ") || strings.HasSuffix(cmd, "/claude") {
			isClaude = true
		}
		if !isClaude {
			continue
		}
		if strings.Contains(cmd, "grep") || strings.HasPrefix(cmd, "/bin/") || strings.HasPrefix(cmd, "-zsh") {
			continue
		}
		claudeProcs[p.PID] = p
	}

	// Read session registry
	sessionMap := map[int]claudeSessionFile{}
	sessDir := filepath.Join(homeDir(), ".claude", "sessions")
	entries, _ := os.ReadDir(sessDir)
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(sessDir, e.Name()))
		if err != nil {
			continue
		}
		var sf claudeSessionFile
		if json.Unmarshal(data, &sf) == nil && sf.PID != 0 {
			sessionMap[sf.PID] = sf
		}
	}

	// Merge
	seenPIDs := map[int]bool{}
	for pid, p := range claudeProcs {
		seenPIDs[pid] = true
		sf := sessionMap[pid]
		cmd := p.Cmd

		sessionID := sf.SessionID
		if sessionID == "" {
			if m := resumeRe.FindStringSubmatch(cmd); m != nil {
				sessionID = m[1]
			}
		}

		cwd := sf.CWD
		// CWD resolved later via batchCWD if still empty

		entrypoint := sf.Entrypoint
		if entrypoint == "" {
			if strings.Contains(cmd, "native-binary/claude") {
				entrypoint = "vscode"
			} else if p.TTY != "??" {
				entrypoint = "cli"
			} else {
				entrypoint = "sdk"
			}
		}

		model := ""
		if m := modelRe.FindStringSubmatch(cmd); m != nil {
			model = m[1]
		}

		var started *time.Time
		if sf.StartedAt > 0 {
			t := time.UnixMilli(sf.StartedAt)
			started = &t
		} else {
			started = p.Started
		}

		perm := ""
		if m := permRe.FindStringSubmatch(cmd); m != nil {
			perm = m[1]
		}

		extra := map[string]string{}
		if perm != "" {
			extra["permission_mode"] = perm
		}
		if sf.Kind != "" {
			extra["kind"] = sf.Kind
		}

		sessions = append(sessions, AgentSession{
			Tool:       "claude",
			PID:        pid,
			SessionID:  sessionID,
			CWD:        cwd,
			StartedAt:  started,
			Entrypoint: entrypoint,
			Model:      model,
			State:      "running",
			Extra:      extra,
		})
	}

	// Dead sessions
	for pid, sf := range sessionMap {
		if seenPIDs[pid] {
			continue
		}
		if pidAlive(pid) {
			continue
		}
		var started *time.Time
		if sf.StartedAt > 0 {
			t := time.UnixMilli(sf.StartedAt)
			started = &t
		}
		sessions = append(sessions, AgentSession{
			Tool:       "claude",
			PID:        pid,
			SessionID:  sf.SessionID,
			CWD:        sf.CWD,
			StartedAt:  started,
			Entrypoint: sf.Entrypoint,
			State:      "dead",
		})
	}

	return sessions
}

// ── Codex discovery ───────────────────────────────────────────────────────

func discoverCodex(psLines []psLine) []AgentSession {
	var sessions []AgentSession

	var serverCount int
	var cliProcs []psLine
	var firstServer *psLine
	for _, p := range psLines {
		if !strings.Contains(p.Cmd, "codex") || strings.Contains(p.Cmd, "grep") {
			continue
		}
		if strings.Contains(p.Cmd, "app-server") {
			serverCount++
			if firstServer == nil {
				cp := p
				firstServer = &cp
			}
		} else if strings.HasPrefix(p.Cmd, "codex") || strings.Contains(p.Cmd, "/codex") {
			cliProcs = append(cliProcs, p)
		}
	}

	// Query threads from DB
	type codexThread struct {
		ID     string
		Title  string
		CWD    string
		Source string
		Branch string
		Tokens int
	}
	var threads []codexThread
	dbPath := filepath.Join(homeDir(), ".codex", "state_5.sqlite")
	if _, err := os.Stat(dbPath); err == nil {
		db, err := sql.Open("sqlite", dbPath+"?mode=ro")
		if err == nil {
			defer db.Close()
			rows, err := db.Query(`SELECT id, title, cwd, source, COALESCE(git_branch,''), COALESCE(tokens_used,0)
				FROM threads ORDER BY rowid DESC LIMIT 20`)
			if err == nil {
				for rows.Next() {
					var t codexThread
					rows.Scan(&t.ID, &t.Title, &t.CWD, &t.Source, &t.Branch, &t.Tokens)
					threads = append(threads, t)
				}
				rows.Close()
			}
		}
	}

	// Summary entry for app-servers
	if serverCount > 0 && firstServer != nil {
		sessions = append(sessions, AgentSession{
			Tool:       "codex",
			PID:        firstServer.PID,
			SessionID:  "",
			CWD:        "(app-server)",
			StartedAt:  firstServer.Started,
			Entrypoint: "vscode",
			State:      "infra",
			Extra: map[string]string{
				"instances":      strconv.Itoa(serverCount),
				"active_threads": strconv.Itoa(len(threads)),
			},
		})
	}

	// CLI procs — CWD resolved later via batchCWD
	for _, p := range cliProcs {
		sessions = append(sessions, AgentSession{
			Tool:       "codex",
			PID:        p.PID,
			StartedAt:  p.Started,
			Entrypoint: "cli",
			State:      "running",
		})
	}

	// Recent threads
	for _, t := range threads {
		if len(threads) > 10 {
			break
		}
		sessions = append(sessions, AgentSession{
			Tool:       "codex",
			SessionID:  t.ID,
			CWD:        t.CWD,
			Title:      t.Title,
			Entrypoint: t.Source,
			State:      "thread",
			Extra: map[string]string{
				"branch": t.Branch,
				"tokens": strconv.Itoa(t.Tokens),
			},
		})
	}

	return sessions
}

// ── OpenCode discovery ───────────────��────────────────────────────────────

var portRe = regexp.MustCompile(`--port\s+(\d+)`)

func discoverOpenCode(psLines []psLine) []AgentSession {
	var sessions []AgentSession

	for _, p := range psLines {
		cmd := p.Cmd
		if !strings.Contains(cmd, "opencode") || strings.Contains(cmd, "grep") {
			continue
		}
		// Only native binary or direct invocations
		isNative := strings.Contains(cmd, "node_modules") && strings.Contains(cmd, "opencode-darwin")
		isDirectBin := strings.HasPrefix(cmd, "opencode") || (strings.Contains(cmd, "/bin/opencode") && !strings.Contains(cmd, "node_modules"))
		isNodeLauncher := strings.Contains(cmd, "node") && strings.Contains(cmd, "opencode") && !isNative

		if isNodeLauncher {
			continue
		}
		if !isNative && !isDirectBin {
			continue
		}

		port := 0
		if m := portRe.FindStringSubmatch(cmd); m != nil {
			port, _ = strconv.Atoi(m[1])
		}

		// CWD resolved later via batchCWD
		sessions = append(sessions, AgentSession{
			Tool:       "opencode",
			PID:        p.PID,
			StartedAt:  p.Started,
			Entrypoint: "tui",
			State:      "running",
			Port:       port,
		})
	}

	// Enrich with DB
	dbPath := filepath.Join(homeDir(), ".local", "share", "opencode", "opencode.db")
	if _, err := os.Stat(dbPath); err == nil && len(sessions) > 0 {
		db, err := sql.Open("sqlite", dbPath+"?mode=ro")
		if err == nil {
			defer db.Close()
			rows, err := db.Query(`SELECT id, title, directory FROM session ORDER BY time_updated DESC LIMIT 20`)
			if err == nil {
				type dbSess struct {
					ID, Title, Dir string
				}
				var dbSessions []dbSess
				for rows.Next() {
					var ds dbSess
					rows.Scan(&ds.ID, &ds.Title, &ds.Dir)
					dbSessions = append(dbSessions, ds)
				}
				rows.Close()

				for i := range sessions {
					for _, ds := range dbSessions {
						if ds.Dir != "" && sessions[i].CWD != "" &&
							strings.TrimRight(ds.Dir, "/") == strings.TrimRight(sessions[i].CWD, "/") {
							sessions[i].SessionID = ds.ID
							sessions[i].Title = ds.Title
							break
						}
					}
				}
			}
		}
	}

	return sessions
}

// ── Discovery ─────────��───────────────────────────────────────────────────

func discoverAll() []AgentSession {
	psLines := getPSLines()
	var sessions []AgentSession
	sessions = append(sessions, discoverClaude(psLines)...)
	sessions = append(sessions, discoverCodex(psLines)...)
	sessions = append(sessions, discoverOpenCode(psLines)...)

	// Batch CWD resolution: one lsof call for all PIDs missing CWD
	var needCWD []int
	for _, s := range sessions {
		if s.PID > 0 && (s.CWD == "" || s.CWD == "?") && s.State != "infra" && s.State != "thread" && s.State != "dead" {
			needCWD = append(needCWD, s.PID)
		}
	}
	if len(needCWD) > 0 {
		cwdMap := batchCWD(needCWD)
		for i := range sessions {
			if sessions[i].CWD == "" || sessions[i].CWD == "?" {
				if cwd, ok := cwdMap[sessions[i].PID]; ok && cwd != "" {
					sessions[i].CWD = cwd
				}
			}
		}
	}

	// Enrich Claude sessions with ai-title from JSONL files
	var claudeSessionIDs []string
	for _, s := range sessions {
		if s.Tool == "claude" && s.Title == "" && s.SessionID != "" {
			claudeSessionIDs = append(claudeSessionIDs, s.SessionID)
		}
	}
	if len(claudeSessionIDs) > 0 {
		titles := loadClaudeTitles(claudeSessionIDs)
		for i := range sessions {
			if sessions[i].Tool == "claude" && sessions[i].Title == "" && sessions[i].SessionID != "" {
				if t, ok := titles[sessions[i].SessionID]; ok {
					sessions[i].Title = t
				}
			}
		}
	}

	stateOrder := map[string]int{"running": 0, "idle": 1, "infra": 2, "thread": 3, "dead": 4}
	sort.Slice(sessions, func(i, j int) bool {
		si, sj := stateOrder[sessions[i].State], stateOrder[sessions[j].State]
		if si != sj {
			return si < sj
		}
		if sessions[i].Tool != sessions[j].Tool {
			return sessions[i].Tool < sessions[j].Tool
		}
		ti, tj := int64(0), int64(0)
		if sessions[i].StartedAt != nil {
			ti = sessions[i].StartedAt.Unix()
		}
		if sessions[j].StartedAt != nil {
			tj = sessions[j].StartedAt.Unix()
		}
		return ti > tj // newest first
	})

	return sessions
}

func findSession(sessions []AgentSession, query string) *AgentSession {
	for i := range sessions {
		s := &sessions[i]
		if query == strconv.Itoa(s.PID) {
			return s
		}
		if s.SessionID != "" && strings.HasPrefix(s.SessionID, query) {
			return s
		}
		if s.ShortID() == query {
			return s
		}
	}
	return nil
}

// ── Display ────────────────────��────────────────────���─────────────────────

func formatTable(sessions []AgentSession, verbose bool) string {
	if len(sessions) == 0 {
		return "  No agent sessions found."
	}

	var lines []string
	if verbose {
		lines = append(lines, c(fmt.Sprintf("  %8s  %-8s  %-7s  %7s  %6s  %-8s  %-20s  %s",
			"ID", "TOOL", "STATE", "PID", "AGE", "FROM", "PROJECT", "TITLE / SESSION"), bold))
	} else {
		lines = append(lines, c(fmt.Sprintf("  %8s  %-8s  %-7s  %7s  %6s  %-8s  %s",
			"ID", "TOOL", "STATE", "PID", "AGE", "FROM", "PROJECT"), bold))
	}

	for _, s := range sessions {
		toolC := toolColors[s.Tool]
		stateC := stateColors[s.State]
		pidStr := "-"
		if s.PID > 0 {
			pidStr = strconv.Itoa(s.PID)
		}

		if verbose {
			title := s.Title
			if title == "" {
				title = s.SessionID
			}
			if len(title) > 40 {
				title = title[:37] + "..."
			}
			lines = append(lines, fmt.Sprintf("  %8s  %-8s  %-7s  %7s  %6s  %-8s  %-20s  %s",
				s.ShortID(), c(s.Tool, toolC), c(s.State, stateC), pidStr, s.Age(), s.Entrypoint, s.ProjectName(), title))
		} else {
			lines = append(lines, fmt.Sprintf("  %8s  %-8s  %-7s  %7s  %6s  %-8s  %s",
				s.ShortID(), c(s.Tool, toolC), c(s.State, stateC), pidStr, s.Age(), s.Entrypoint, s.ProjectName()))
		}
	}

	return strings.Join(lines, "\n")
}

func printInfo(s *AgentSession) {
	fmt.Printf("\n%sSession: %s%s\n", bold, s.ShortID(), reset)
	fmt.Printf("  Tool:       %s\n", c(s.Tool, toolColors[s.Tool]))
	fmt.Printf("  State:      %s\n", c(s.State, stateColors[s.State]))
	fmt.Printf("  PID:        %d\n", s.PID)
	if s.SessionID != "" {
		fmt.Printf("  Session ID: %s\n", s.SessionID)
	}
	fmt.Printf("  CWD:        %s\n", s.CWD)
	fmt.Printf("  Project:    %s\n", s.ProjectName())
	if s.StartedAt != nil {
		fmt.Printf("  Started:    %s\n", s.StartedAt.Format("2006-01-02 15:04:05"))
	}
	fmt.Printf("  Age:        %s\n", s.Age())
	fmt.Printf("  Entrypoint: %s\n", s.Entrypoint)
	if s.Model != "" {
		fmt.Printf("  Model:      %s\n", s.Model)
	}
	if s.Port > 0 {
		fmt.Printf("  Port:       %d\n", s.Port)
	}
	for k, v := range s.Extra {
		if v != "" {
			fmt.Printf("  %-11s %s\n", k, v)
		}
	}

	fmt.Printf("\n%sResume command:%s\n", bold, reset)
	switch s.Tool {
	case "claude":
		if s.SessionID != "" {
			fmt.Printf("  claude --resume %s\n", s.SessionID)
		}
		if s.CWD != "" {
			fmt.Printf("  cd %s && claude -c\n", s.CWD)
		}
	case "codex":
		if s.SessionID != "" {
			fmt.Printf("  codex resume %s\n", s.SessionID)
		}
	case "opencode":
		if s.Port > 0 {
			fmt.Printf("  opencode attach http://localhost:%d\n", s.Port)
		}
		if s.SessionID != "" {
			fmt.Printf("  opencode --session %s\n", s.SessionID)
		}
	}
	fmt.Println()
}

// ── Commands ────────────────────────────────────���─────────────────────────

func cmdList(verbose bool) {
	sessions := discoverAll()

	var running, infra, dead, threads []AgentSession
	for _, s := range sessions {
		switch s.State {
		case "running":
			running = append(running, s)
		case "infra":
			infra = append(infra, s)
		case "dead":
			dead = append(dead, s)
		case "thread":
			threads = append(threads, s)
		}
	}

	fmt.Printf("\n%s▸ Running agents (%d)%s\n", bold, len(running), reset)
	fmt.Println(formatTable(running, verbose))

	if len(infra) > 0 {
		fmt.Printf("\n%s▸ Infrastructure%s\n", dim, reset)
		for _, s := range infra {
			inst := s.Extra["instances"]
			thr := s.Extra["active_threads"]
			fmt.Printf("  %s app-server: %s instances, %s recent threads\n",
				c("codex", toolColors["codex"]), inst, thr)
		}
	}

	if len(threads) > 0 {
		fmt.Printf("\n%s▸ Recent codex threads (%d)%s\n", bold, len(threads), reset)
		fmt.Println(formatTable(threads, verbose))
	}

	if len(dead) > 0 {
		fmt.Printf("\n%s▸ Stale sessions (%d) — process exited, session file remains%s\n", dim, len(dead), reset)
		fmt.Println(formatTable(dead, verbose))
	}

	tools := map[string]int{}
	for _, s := range running {
		tools[s.Tool]++
	}
	var parts []string
	for _, t := range []string{"claude", "codex", "opencode"} {
		if n, ok := tools[t]; ok {
			parts = append(parts, fmt.Sprintf("%d %s", n, t))
		}
	}
	fmt.Printf("\n  %s%d running (%s)%s\n\n", dim, len(running), strings.Join(parts, ", "), reset)
}

func cmdProjects() {
	sessions := discoverAll()

	var running []AgentSession
	for _, s := range sessions {
		if s.State == "running" {
			running = append(running, s)
		}
	}

	// Group by project
	projectOrder := []string{}
	projects := map[string][]AgentSession{}
	for _, s := range running {
		proj := s.ProjectName()
		if _, exists := projects[proj]; !exists {
			projectOrder = append(projectOrder, proj)
		}
		projects[proj] = append(projects[proj], s)
	}

	// Sort by count descending
	sort.Slice(projectOrder, func(i, j int) bool {
		return len(projects[projectOrder[i]]) > len(projects[projectOrder[j]])
	})

	fmt.Printf("\n%s▸ Projects (%d)%s\n\n", bold, len(projectOrder), reset)

	for _, proj := range projectOrder {
		agents := projects[proj]

		// Tool counts
		toolCounts := map[string]int{}
		for _, a := range agents {
			toolCounts[a.Tool]++
		}
		var toolParts []string
		for _, t := range []string{"claude", "codex", "opencode"} {
			if n, ok := toolCounts[t]; ok {
				letter := strings.ToUpper(t[:1])
				toolParts = append(toolParts, c(fmt.Sprintf("%d%s", n, letter), toolColors[t]))
			}
		}

		// Age range
		var withTime []*AgentSession
		for i := range agents {
			if agents[i].StartedAt != nil {
				withTime = append(withTime, &agents[i])
			}
		}
		var ageStr string
		if len(withTime) > 0 {
			oldest := withTime[0]
			newest := withTime[0]
			for _, a := range withTime {
				if a.StartedAt.Before(*oldest.StartedAt) {
					oldest = a
				}
				if a.StartedAt.After(*newest.StartedAt) {
					newest = a
				}
			}
			if oldest != newest {
				ageStr = fmt.Sprintf("age: %s → %s", oldest.Age(), newest.Age())
			} else {
				ageStr = fmt.Sprintf("age: %s", newest.Age())
			}
		}

		cwd := agents[0].CWD
		fmt.Printf("  %s%-24s%s %3d agents  %s\n", bold, proj, reset, len(agents), strings.Join(toolParts, " "))
		if ageStr != "" {
			fmt.Printf("  %s%-24s %s  %s%s\n", dim, "", ageStr, cwd, reset)
		}

		// Sort agents by tool
		sort.Slice(agents, func(i, j int) bool {
			return agents[i].Tool < agents[j].Tool
		})

		for _, a := range agents {
			toolC := toolColors[a.Tool]
			letter := strings.ToUpper(a.Tool[:1])
			title := a.Title
			if len(title) > 30 {
				title = title[:27] + "..."
			}
			fmt.Printf("    %s %s  pid=%-6d %6s  %-8s  %s\n",
				c(letter, toolC), a.ShortID(), a.PID, a.Age(), a.Entrypoint, title)
		}
		fmt.Println()
	}
}

func cmdInfo(query string) {
	sessions := discoverAll()
	s := findSession(sessions, query)
	if s == nil {
		fmt.Fprintf(os.Stderr, "No session matching '%s'\n", query)
		os.Exit(1)
	}
	printInfo(s)
}

func cmdAttach(query string) {
	sessions := discoverAll()
	s := findSession(sessions, query)
	if s == nil {
		fmt.Fprintf(os.Stderr, "No session matching '%s'\n", query)
		os.Exit(1)
	}
	printInfo(s)

	var cmd string
	switch s.Tool {
	case "opencode":
		if s.Port > 0 {
			cmd = fmt.Sprintf("opencode attach http://localhost:%d", s.Port)
		} else if s.SessionID != "" {
			cmd = fmt.Sprintf("cd %s && opencode --session %s", s.CWD, s.SessionID)
		}
	case "claude":
		if s.SessionID != "" {
			cmd = fmt.Sprintf("cd %s && claude --resume %s", s.CWD, s.SessionID)
		}
	case "codex":
		if s.SessionID != "" {
			cmd = fmt.Sprintf("cd %s && codex resume %s", s.CWD, s.SessionID)
		}
	}

	if cmd == "" {
		fmt.Fprintln(os.Stderr, "Cannot determine attach command for this session.")
		os.Exit(1)
	}

	fmt.Printf("%sRunning:%s %s\n", bold, reset, cmd)
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/zsh"
	}
	syscall.Exec(shell, []string{shell, "-c", cmd}, os.Environ())
}

func cmdWatch() {
	for {
		// Clear screen
		fmt.Print("\033[2J\033[H")
		fmt.Printf("%saps%s — agent process status  %s(refreshing every 2s, ^C to quit)%s\n", bold, reset, dim, reset)
		cmdList(false)
		time.Sleep(2 * time.Second)
	}
}

func cmdJSON() {
	sessions := discoverAll()
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	enc.Encode(sessions)
}

// ── Main ──────────────────────────────────────────────────────────────────

const usage = `aps — Agent Process Status. Like ps but for AI coding agents.

Usage:
    aps              list all running agent sessions
    aps list [-v]    same, with optional verbose output
    aps projects     group by project (the dashboard)
    aps info <id>    detailed info on a session
    aps attach <id>  resume/attach to a session
    aps watch        live refresh every 2s
    aps json         machine-readable output
`

func main() {
	args := os.Args[1:]

	if len(args) == 0 || args[0] == "list" {
		verbose := false
		for _, a := range args {
			if a == "-v" || a == "--verbose" {
				verbose = true
			}
		}
		cmdList(verbose)
	} else {
		switch args[0] {
		case "projects", "p":
			cmdProjects()
		case "watch":
			cmdWatch()
		case "info":
			if len(args) < 2 {
				fmt.Fprintln(os.Stderr, "Usage: aps info <id>")
				os.Exit(1)
			}
			cmdInfo(args[1])
		case "attach":
			if len(args) < 2 {
				fmt.Fprintln(os.Stderr, "Usage: aps attach <id>")
				os.Exit(1)
			}
			cmdAttach(args[1])
		case "json":
			cmdJSON()
		case "-h", "--help", "help":
			fmt.Print(usage)
		default:
			cmdInfo(args[0])
		}
	}
}
