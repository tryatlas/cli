package store

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tryatlas/cli/internal/hosts"
)

var home = hosts.Server{URL: "http://localhost:8000", Features: map[string]bool{"sync": true}}

// boundStore is a store with one sent row, bound to remote on srv.
func boundStore(t *testing.T, srv hosts.Server, remote string) *Store {
	t.Helper()
	s, err := Open(t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	bindTo(t, s, srv, remote)
	if _, err := s.db.Exec(`INSERT INTO agent_session (id, workspace_id, source, native_session_id, started_at, updated_at, sync_state, sync_attempts)
	    VALUES ('as-1', 'w', 'acp', 'n', 'x', 'x', 'sent', 3)`); err != nil {
		t.Fatal(err)
	}
	return s
}

func bindTo(t *testing.T, s *Store, srv hosts.Server, remote string) {
	t.Helper()
	if err := s.BindCloud(context.Background(), srv, Binding{WorkspaceID: s.Root, Root: s.Root, OrgID: str("org_1"), RemoteWorkspaceID: &remote, Enabled: true}, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func rowState(t *testing.T, s *Store) string {
	t.Helper()
	var v string
	if err := s.db.QueryRow(`SELECT sync_state || ':' || sync_attempts FROM agent_session`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestTheRecordIsTheContractsFile(t *testing.T) {
	s := boundStore(t, home, "ws_1")
	b, err := os.ReadFile(filepath.Join(s.Root, ".atlas", "server.json"))
	if want := "{\n  \"url\": \"http://localhost:8000\",\n  \"workspaceId\": \"ws_1\"\n}"; err != nil || string(b) != want {
		t.Fatalf("%s %v", b, err)
	}
	bindTo(t, s, hosts.Cloud, "ws_2")
	if b, _ := os.ReadFile(filepath.Join(s.Root, ".atlas", "server.json")); !strings.Contains(string(b), `"url": null`) {
		t.Fatalf("%s", b)
	}
	if left, _ := filepath.Glob(filepath.Join(s.Root, ".atlas", "server-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestANewDestinationIsSentEverything(t *testing.T) {
	ctx := context.Background()
	local := func(s *Store) {
		if err := s.PutBinding(ctx, Binding{WorkspaceID: s.Root, Root: s.Root, Mode: ModeLocal, Enabled: true}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		do   func(*Store)
		want string
	}{
		"the same one":                     {func(s *Store) { bindTo(t, s, hosts.Cloud, "ws_1") }, "sent:3"},
		"the same one, local in between":   {func(s *Store) { local(s); bindTo(t, s, hosts.Cloud, "ws_1") }, "sent:3"},
		"another Project":                  {func(s *Store) { bindTo(t, s, hosts.Cloud, "ws_2") }, "pending:0"},
		"the same id on another server":    {func(s *Store) { bindTo(t, s, home, "ws_1") }, "pending:0"},
		"another server, local in between": {func(s *Store) { local(s); bindTo(t, s, home, "ws_1") }, "pending:0"},
		"before there were records": {func(s *Store) {
			_ = os.Remove(serverPath(s.Root))
			local(s)
			bindTo(t, s, home, "ws_1")
		}, "pending:0"},
		"an unreadable record": {func(s *Store) {
			_ = os.WriteFile(serverPath(s.Root), []byte("{"), 0o600)
			bindTo(t, s, hosts.Cloud, "ws_1")
		}, "pending:0"},
		"after a crash between the two writes": {func(s *Store) {
			_ = recordServer(s.Root, ProjectServer{WorkspaceID: "ws_2"})
			bindTo(t, s, hosts.Cloud, "ws_2")
		}, "pending:0"},
	} {
		s := boundStore(t, hosts.Cloud, "ws_1")
		c.do(s)
		if got := rowState(t, s); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}

// Oracle: the client contract's A6.
func TestMaySend(t *testing.T) {
	ctx := context.Background()
	in := []string{"org_1"}
	for _, c := range []struct {
		name  string
		bound hosts.Server
		file  string // replaces server.json; "-" removes it
		by    Sender
		says  string // "" may send
	}{
		{"its server", home, "", Sender{home, in}, ""},
		{"Atlas Cloud", hosts.Cloud, "", Sender{hosts.Cloud, in}, ""},
		{"no record is Atlas Cloud", hosts.Cloud, "-", Sender{hosts.Cloud, in}, ""},
		{"no record, signed in elsewhere", hosts.Cloud, "-", Sender{home, in}, "syncs to Atlas Cloud, and you are signed in to localhost:8000"},
		{"another server", home, "", Sender{hosts.Cloud, in}, "syncs to localhost:8000, and you are signed in to Atlas Cloud"},
		{"unreadable", home, "{", Sender{home, in}, "cannot be read"},
		{"an empty address", home, `{"url":"","workspaceId":"ws_1"}`, Sender{hosts.Cloud, in}, "cannot be read"},
		{"disagrees", home, `{"url":"http://localhost:8000","workspaceId":"ws_9"}`, Sender{home, in}, "disagree"},
		{"no sync there", home, "", Sender{hosts.Server{URL: home.URL}, in}, "does not sync"},
		{"organisations unknown", home, "", Sender{home, nil}, "not known yet"},
		{"not a member", home, "", Sender{home, []string{"org_2"}}, "not in"},
		{"in none", home, "", Sender{home, []string{}}, "not in"},
	} {
		s := boundStore(t, c.bound, "ws_1")
		switch c.file {
		case "":
		case "-":
			_ = os.Remove(serverPath(s.Root))
		default:
			_ = os.WriteFile(serverPath(s.Root), []byte(c.file), 0o600)
		}
		b, _ := s.Binding(ctx)
		got := MaySend(s.Root, b, c.by)
		if (got == nil) != (c.says == "") || (got != nil && !strings.Contains(got.Reason, c.says)) {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}
