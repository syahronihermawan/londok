package claude

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

const (
	idNamed   = "11111111-1111-4111-8111-111111111111"
	idList    = "22222222-2222-4222-8222-222222222222"
	idEmpty   = "33333333-3333-4333-8333-333333333333"
	idRenamed = "44444444-4444-4444-8444-444444444444"
	idBroken  = "55555555-5555-4555-8555-555555555555"
)

// Conversations reads Claude Code's transcripts in the agent's working
// directory, in the configuration directory its env names, newest first.
func TestConversations(t *testing.T) {
	config := t.TempDir()
	def := domain.AgentDefinition{WorkingDir: "/home/me/my proj.x_1", Env: map[string]string{"CLAUDE_CONFIG_DIR": config}}
	dir := filepath.Join(config, "projects", "-home-me-my-proj-x-1")
	if err := os.MkdirAll(filepath.Join(dir, idNamed), 0o700); err != nil { // a session's own directory
		t.Fatal(err)
	}
	now := time.Now()
	write := func(id string, age time.Duration, lines ...string) {
		t.Helper()
		path := filepath.Join(dir, id+".jsonl")
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		os.Chtimes(path, now.Add(-age), now.Add(-age))
	}
	write(idNamed, time.Hour,
		`{"type":"custom-title","customTitle":"Londok"}`,
		`{"type":"user","message":{"role":"user","content":"Coba kamu pahami codebase ini"}}`)
	write(idList, 2*time.Hour,
		`{"type":"mode","mode":"normal"}`,
		`{"type":"user","isMeta":true,"message":{"role":"user","content":"meta"}}`,
		`{"type":"user","message":{"role":"user","content":"<command-name>/model</command-name>"}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"image"},{"type":"text","text":"fix\nthe\tlogin   redirect\u001b[31m"}]}}`)
	write(idEmpty, time.Minute, `{"type":"mode","mode":"normal"}`, `{"type":"permission-mode"}`)
	padding := `{"type":"attachment","x":"` + strings.Repeat("x", 1000) + `"}`
	big := []string{`{"type":"user","message":{"role":"user","content":"first words"}}`}
	for range 200 {
		big = append(big, padding)
	}
	write(idRenamed, 3*time.Hour, append(big, `{"type":"custom-title","customTitle":"`+strings.Repeat("long ", 30)+`"}`)...)
	write(idBroken, 4*time.Hour, `{"type":"user","message":{"role":"user","content":"kept"`, `not json`, `{"type":"assistant"}`)
	write("notes", 0, `{"type":"user","message":{"role":"user","content":"not a conversation"}}`)

	got, err := Provider{}.Conversations(context.Background(), def)
	if err != nil {
		t.Fatal(err)
	}
	var ids, titles []string
	for _, c := range got {
		ids, titles = append(ids, c.ID), append(titles, c.Title)
	}
	if want := []string{idNamed, idList, idRenamed, idBroken}; !slices.Equal(ids, want) {
		t.Fatalf("ids = %q, want %q (newest first, without the empty one)", ids, want)
	}
	long := strings.TrimSpace(strings.Repeat("long ", 16))
	if want := []string{"Londok", "fix the login redirect [31m", long[:79] + "…", ""}; !slices.Equal(titles, want) {
		t.Errorf("titles = %q\nwant     %q", titles, want)
	}
	if got[0].Size == 0 || !got[0].UpdatedAt.Before(now) {
		t.Errorf("first = %+v", got[0])
	}

	// No transcripts there yet.
	def.WorkingDir = "/elsewhere"
	if got, err := (Provider{}).Conversations(context.Background(), def); err != nil || len(got) != 0 {
		t.Errorf("elsewhere = %v, %v", got, err)
	}
}

// A resumed session continues the conversation under Londok's hooks; a
// fork continues a copy under the ID Londok chose.
func TestLaunchResume(t *testing.T) {
	req := app.LaunchRequest{SessionID: "new-id", Hook: []string{"hook"}, Resume: idNamed}
	launch, err := Provider{}.Launch(domain.AgentDefinition{}, req)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(launch.Args[:2], []string{"--resume", idNamed}) || slices.Contains(launch.Args, "--session-id") || !slices.Contains(launch.Args, "--settings") {
		t.Errorf("resume args = %q", launch.Args)
	}
	if launch.SessionID != idNamed {
		t.Errorf("resume session ID = %q", launch.SessionID)
	}

	req.Fork = true
	if launch, err = (Provider{}).Launch(domain.AgentDefinition{}, req); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(launch.Args[:5], []string{"--resume", idNamed, "--fork-session", "--session-id", "new-id"}) || launch.SessionID != "new-id" {
		t.Errorf("fork args = %q, session %q", launch.Args, launch.SessionID)
	}

	req.Resume = "--dangerously-skip-permissions"
	if _, err := (Provider{}).Launch(domain.AgentDefinition{}, req); err == nil || !strings.Contains(err.Error(), "invalid conversation ID") {
		t.Errorf("a flag as the ID: %v", err)
	}
}
