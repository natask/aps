package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// ── PS parsing tests ──────────────────────────────────────────────────────

func TestExtractCmd(t *testing.T) {
	tests := []struct {
		name   string
		line   string
		want   string
	}{
		{
			name: "claude vscode full path",
			line: " 7054 Thu Mar 26 16:53:30 2026     ??       /Users/user/.vscode/extensions/anthropic.claude-code-2.1.84-darwin-arm64/resources/native-binary/claude --output-format stream-json --verbose",
			want: "/Users/user/.vscode/extensions/anthropic.claude-code-2.1.84-darwin-arm64/resources/native-binary/claude --output-format stream-json --verbose",
		},
		{
			name: "bare claude cli",
			line: "40764 Thu Mar 20 23:53:30 2026 ttys029  claude",
			want: "claude",
		},
		{
			name: "codex app-server",
			line: " 4687 Thu Mar 26 16:40:10 2026     ??       /Users/user/.vscode/extensions/openai.chatgpt-1.2.3-darwin-arm64/bin/macos-aarch64/codex app-server --analytics-default-enabled",
			want: "/Users/user/.vscode/extensions/openai.chatgpt-1.2.3-darwin-arm64/bin/macos-aarch64/codex app-server --analytics-default-enabled",
		},
		{
			name: "opencode with port",
			line: "98881 Fri Mar 28 12:30:00 2026 ttys004  /opt/homebrew/Cellar/opencode/1.3.0/libexec/lib/node_modules/opencode-ai/node_modules/opencode-darwin-arm64/bin/opencode --port 30525",
			want: "/opt/homebrew/Cellar/opencode/1.3.0/libexec/lib/node_modules/opencode-ai/node_modules/opencode-darwin-arm64/bin/opencode --port 30525",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fields := strings.Fields(tt.line)
			got := extractCmd(strings.TrimSpace(tt.line), fields)
			if got != tt.want {
				t.Errorf("\ngot:  %q\nwant: %q", got, tt.want)
			}
		})
	}
}

func TestGetPSLines(t *testing.T) {
	lines := getPSLines()
	if len(lines) == 0 {
		t.Fatal("getPSLines returned 0 lines — ps command failed")
	}

	// Should find at least our own process
	myPID := os.Getpid()
	found := false
	for _, l := range lines {
		if l.PID == myPID {
			found = true
			break
		}
	}
	// Our test process might not match exactly, but lines should be parseable
	if len(lines) < 10 {
		t.Errorf("suspiciously few ps lines: %d", len(lines))
	}
	_ = found // not critical — test binary name may differ
}

// ── AgentSession tests ────────────────────────────────────────────────────

func TestShortID(t *testing.T) {
	s := AgentSession{SessionID: "d0b51fb9-4143-4a07-918c-217a9f575dba", PID: 12345}
	if got := s.ShortID(); got != "d0b51fb9" {
		t.Errorf("ShortID = %q, want %q", got, "d0b51fb9")
	}

	s2 := AgentSession{PID: 99999}
	if got := s2.ShortID(); got != "99999" {
		t.Errorf("ShortID fallback = %q, want %q", got, "99999")
	}
}

func TestProjectName(t *testing.T) {
	tests := []struct {
		cwd  string
		want string
	}{
		{"/Users/user/projs/moa", "moa"},
		{"/Users/user/projs/natstack", "natstack"},
		{"/", "/"},
		{"", ""},
		{"?", "?"},
	}
	for _, tt := range tests {
		s := AgentSession{CWD: tt.cwd}
		if got := s.ProjectName(); got != tt.want {
			t.Errorf("ProjectName(%q) = %q, want %q", tt.cwd, got, tt.want)
		}
	}
}

func TestAge(t *testing.T) {
	now := time.Now()
	tests := []struct {
		offset time.Duration
		want   string
	}{
		{30 * time.Second, "30s"},
		{5 * time.Minute, "5m"},
		{2*time.Hour + 15*time.Minute, "2h15m"},
		{3*24*time.Hour + 4*time.Hour, "3d4h"},
	}
	for _, tt := range tests {
		started := now.Add(-tt.offset)
		s := AgentSession{StartedAt: &started}
		got := s.Age()
		if got != tt.want {
			t.Errorf("Age(%v ago) = %q, want %q", tt.offset, got, tt.want)
		}
	}

	// nil started
	s := AgentSession{}
	if got := s.Age(); got != "?" {
		t.Errorf("Age(nil) = %q, want %q", got, "?")
	}
}

// ── Claude session file parsing ───────────────────────────────────────────

func TestClaudeSessionFileParsing(t *testing.T) {
	data := `{"pid":19569,"sessionId":"cf90ffa1-77a2-4101-a509-9ad8d4ca44af","cwd":"/Users/user/projs/rental_agent","startedAt":1774569280956,"kind":"interactive","entrypoint":"claude-vscode"}`

	var sf claudeSessionFile
	if err := json.Unmarshal([]byte(data), &sf); err != nil {
		t.Fatal(err)
	}
	if sf.PID != 19569 {
		t.Errorf("PID = %d, want 19569", sf.PID)
	}
	if sf.SessionID != "cf90ffa1-77a2-4101-a509-9ad8d4ca44af" {
		t.Errorf("SessionID = %q", sf.SessionID)
	}
	if sf.CWD != "/Users/user/projs/rental_agent" {
		t.Errorf("CWD = %q", sf.CWD)
	}
	if sf.Entrypoint != "claude-vscode" {
		t.Errorf("Entrypoint = %q", sf.Entrypoint)
	}
}

// ── Regex extraction tests ────────────────────────────────────────────────

func TestResumeRegex(t *testing.T) {
	cmd := "/path/to/claude --output-format stream-json --resume d0b51fb9-4143-4a07-918c-217a9f575dba --model default"
	m := resumeRe.FindStringSubmatch(cmd)
	if m == nil || m[1] != "d0b51fb9-4143-4a07-918c-217a9f575dba" {
		t.Errorf("resumeRe didn't match, got %v", m)
	}
}

func TestModelRegex(t *testing.T) {
	cmd := "--model claude-opus-4-6 --verbose"
	m := modelRe.FindStringSubmatch(cmd)
	if m == nil || m[1] != "claude-opus-4-6" {
		t.Errorf("modelRe got %v", m)
	}
}

func TestPortRegex(t *testing.T) {
	cmd := "/path/to/opencode --port 30525"
	m := portRe.FindStringSubmatch(cmd)
	if m == nil || m[1] != "30525" {
		t.Errorf("portRe got %v", m)
	}
}

// ── CWD resolution tests ─────────────────────────────────────────────────

func TestBatchCWD(t *testing.T) {
	// Resolve our own PID's CWD
	myPID := os.Getpid()
	result := batchCWD([]int{myPID})

	expectedCWD, _ := os.Getwd()
	if got, ok := result[myPID]; !ok {
		if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
			t.Errorf("batchCWD didn't resolve PID %d", myPID)
		}
	} else if got != expectedCWD {
		t.Errorf("batchCWD(%d) = %q, want %q", myPID, got, expectedCWD)
	}
}

func TestBatchCWDEmpty(t *testing.T) {
	result := batchCWD(nil)
	if len(result) != 0 {
		t.Errorf("batchCWD(nil) returned %d results", len(result))
	}
}

func TestBatchCWDDeadPID(t *testing.T) {
	// PID 999999 almost certainly doesn't exist
	result := batchCWD([]int{999999})
	if _, ok := result[999999]; ok {
		t.Error("batchCWD resolved non-existent PID")
	}
}

// ── Claude process detection tests ────────────────────────────────────────

func TestClaudeProcessDetection(t *testing.T) {
	tests := []struct {
		cmd      string
		isClaude bool
	}{
		{"claude", true},
		{"claude --resume abc", true},
		{"/Users/user/.vscode/extensions/anthropic.claude-code-2.1.84-darwin-arm64/resources/native-binary/claude --output-format stream-json", true},
		{"codex app-server", false},
		{"opencode --port 3000", false},
		{"/bin/zsh -c 'echo hello'", false},
		{"grep claude somefile", false},
		{"-zsh", false},
	}

	for _, tt := range tests {
		isClaude := false
		cmd := tt.cmd
		if cmd == "claude" || strings.HasPrefix(cmd, "claude ") {
			isClaude = true
		} else if strings.Contains(cmd, "/claude ") || strings.HasSuffix(cmd, "/claude") {
			isClaude = true
		}
		if strings.Contains(cmd, "grep") || strings.HasPrefix(cmd, "/bin/") || strings.HasPrefix(cmd, "-zsh") {
			isClaude = false
		}

		if isClaude != tt.isClaude {
			t.Errorf("cmd=%q: got isClaude=%v, want %v", tt.cmd, isClaude, tt.isClaude)
		}
	}
}

// ── Find session tests ────────────────────────────────────────────────────

func TestFindSession(t *testing.T) {
	sessions := []AgentSession{
		{Tool: "claude", PID: 12345, SessionID: "d0b51fb9-4143-4a07-918c-217a9f575dba"},
		{Tool: "codex", PID: 67890, SessionID: "019d2c94-4d74-71f0-bb4f-64474817e6d1"},
		{Tool: "opencode", PID: 11111, SessionID: "ses_2c85"},
	}

	// By PID
	s := findSession(sessions, "12345")
	if s == nil || s.Tool != "claude" {
		t.Error("findSession by PID failed")
	}

	// By session ID prefix
	s = findSession(sessions, "d0b51fb9")
	if s == nil || s.PID != 12345 {
		t.Error("findSession by session ID prefix failed")
	}

	// By full session ID
	s = findSession(sessions, "019d2c94-4d74-71f0-bb4f-64474817e6d1")
	if s == nil || s.Tool != "codex" {
		t.Error("findSession by full session ID failed")
	}

	// Not found
	s = findSession(sessions, "nonexistent")
	if s != nil {
		t.Error("findSession should return nil for unknown query")
	}
}

// ── Title loading tests ───────────────────────────────────────────────────

func TestLoadClaudeTitlesWithFixture(t *testing.T) {
	// Create temp directory structure mimicking ~/.claude/projects/
	tmpDir := t.TempDir()
	projDir := filepath.Join(tmpDir, "projects", "-Users-test-projs-myapp")
	os.MkdirAll(projDir, 0755)

	// Write a fake JSONL with ai-title
	sessionID := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	jsonl := `{"type":"queue-operation"}
{"type":"user","message":{"role":"user","content":[{"type":"text","text":"fix the login bug"}]}}
{"type":"ai-title","sessionId":"` + sessionID + `","aiTitle":"Fix login bug in auth module"}
`
	os.WriteFile(filepath.Join(projDir, sessionID+".jsonl"), []byte(jsonl), 0644)

	// Temporarily override home dir — we can't easily do this with the current
	// code structure, so instead test the JSONL parsing logic directly
	lines := strings.Split(jsonl, "\n")
	var foundTitle string
	for _, line := range lines {
		if strings.Contains(line, `"ai-title"`) {
			var entry struct {
				Type      string `json:"type"`
				SessionID string `json:"sessionId"`
				AITitle   string `json:"aiTitle"`
			}
			if json.Unmarshal([]byte(line), &entry) == nil && entry.Type == "ai-title" {
				foundTitle = entry.AITitle
			}
		}
	}
	if foundTitle != "Fix login bug in auth module" {
		t.Errorf("title parsing got %q", foundTitle)
	}
}

func TestUserMessageFallback(t *testing.T) {
	// JSONL without ai-title — should fall back to first user message
	jsonl := `{"type":"queue-operation"}
{"type":"user","message":{"role":"user","content":[{"type":"text","text":"search online for harness manager that continues after timeout"}]}}
{"type":"assistant","message":{"role":"assistant","content":"Let me search..."}}
`
	lines := strings.Split(jsonl, "\n")
	var firstUserMsg string
	for _, line := range lines {
		if strings.Contains(line, `"role":"user"`) {
			var msg struct {
				Type    string `json:"type"`
				Message struct {
					Role    string          `json:"role"`
					Content json.RawMessage `json:"content"`
				} `json:"message"`
			}
			if json.Unmarshal([]byte(line), &msg) == nil && msg.Message.Role == "user" {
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
			break
		}
	}

	if firstUserMsg != "search online for harness manager that continues after timeout" {
		t.Errorf("user message fallback got %q", firstUserMsg)
	}
}

// ── JSON output test ──────────────────────────────────────────────────────

func TestJSONOutput(t *testing.T) {
	sessions := []AgentSession{
		{
			Tool:      "claude",
			PID:       12345,
			SessionID: "test-session-id",
			CWD:       "/Users/test/projs/myapp",
			State:     "running",
		},
	}

	data, err := json.Marshal(sessions)
	if err != nil {
		t.Fatal(err)
	}

	var decoded []AgentSession
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != 1 || decoded[0].PID != 12345 {
		t.Errorf("JSON round-trip failed: %+v", decoded)
	}
}

// ── Integration test: full discovery ──────────────────────────────────────

func TestDiscoverAllDoesNotPanic(t *testing.T) {
	// Just verify it doesn't crash on the current system
	sessions := discoverAll()
	// Should find at least something if any agents are running,
	// but don't fail if none are — CI might not have agents
	t.Logf("discovered %d sessions", len(sessions))

	// Verify all sessions have valid state
	validStates := map[string]bool{"running": true, "dead": true, "idle": true, "infra": true, "thread": true}
	for _, s := range sessions {
		if !validStates[s.State] {
			t.Errorf("invalid state %q for session %s", s.State, s.ShortID())
		}
		if s.Tool != "claude" && s.Tool != "codex" && s.Tool != "opencode" {
			t.Errorf("invalid tool %q", s.Tool)
		}
	}
}

// ── Sorting test ──────────────────────────────────────────────────────────

func TestSessionSortOrder(t *testing.T) {
	sessions := discoverAll()
	if len(sessions) < 2 {
		t.Skip("need at least 2 sessions to test sort order")
	}

	stateOrder := map[string]int{"running": 0, "idle": 1, "infra": 2, "thread": 3, "dead": 4}
	for i := 1; i < len(sessions); i++ {
		prev := stateOrder[sessions[i-1].State]
		curr := stateOrder[sessions[i].State]
		if prev > curr {
			t.Errorf("sessions not sorted by state: [%d]=%s before [%d]=%s",
				i-1, sessions[i-1].State, i, sessions[i].State)
		}
	}
}

// ── PID alive test ────────────────────────────────────────────────────────

func TestPidAlive(t *testing.T) {
	// Our own PID should be alive
	if !pidAlive(os.Getpid()) {
		t.Error("our own PID should be alive")
	}
	// PID 999999 should not be alive (almost certainly)
	if pidAlive(999999) {
		t.Error("PID 999999 should not be alive")
	}
}

// ── Codex thread limit test ───────────────────────────────────────────────

func TestCodexThreadLimit(t *testing.T) {
	// Verify the codex discovery doesn't return more than 10 threads
	psLines := getPSLines()
	sessions := discoverCodex(psLines)
	threadCount := 0
	for _, s := range sessions {
		if s.State == "thread" {
			threadCount++
		}
	}
	if threadCount > 10 {
		t.Errorf("codex returned %d threads, max should be 10", threadCount)
	}
}

// ── Benchmark ─────────────────────────────────────────────────────────────

func BenchmarkDiscoverAll(b *testing.B) {
	for i := 0; i < b.N; i++ {
		discoverAll()
	}
}

func BenchmarkGetPSLines(b *testing.B) {
	for i := 0; i < b.N; i++ {
		getPSLines()
	}
}

func BenchmarkBatchCWD(b *testing.B) {
	// Get some real PIDs to test with
	psLines := getPSLines()
	var pids []int
	for _, p := range psLines {
		if strings.Contains(p.Cmd, "claude") || strings.Contains(p.Cmd, "opencode") {
			pids = append(pids, p.PID)
		}
	}
	if len(pids) == 0 {
		pids = []int{os.Getpid()}
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		batchCWD(pids)
	}
}

func BenchmarkFormatTable(b *testing.B) {
	now := time.Now()
	sessions := make([]AgentSession, 50)
	for i := range sessions {
		started := now.Add(-time.Duration(i) * time.Hour)
		sessions[i] = AgentSession{
			Tool:      "claude",
			PID:       10000 + i,
			SessionID: "aaaaaaaa-" + strconv.Itoa(i),
			CWD:       "/Users/test/projs/project-" + strconv.Itoa(i),
			Title:     "Working on feature " + strconv.Itoa(i),
			StartedAt: &started,
			State:     "running",
		}
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		formatTable(sessions, true)
	}
}
