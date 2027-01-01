package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tryatlas/cli/internal/auth"
	"github.com/tryatlas/cli/internal/capture/store"
	"github.com/tryatlas/cli/internal/hosts"
)

// homeServer is a self-hosted Atlas server under one address, beside an Atlas
// Cloud whose every address is a trap: nothing may reach it with a self-hosted
// account (the client contract, A9).
type homeServer struct {
	*httptest.Server
	mu    sync.Mutex
	calls []string
	trap  []string
	// claims is the address the server says it is at; "" is its own.
	claims     string
	features   string
	needsSetup bool
}

func (h *homeServer) heard(what string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, c := range h.calls {
		if strings.HasPrefix(c, what) {
			n++
		}
	}
	return n
}

func (h *homeServer) trapped() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.trap...)
}

func newHomeServer(t *testing.T) (*homeServer, auth.Store) {
	t.Helper()
	h := &homeServer{features: `{"sync":true,"groups":false,"chat":false}`}
	rt := routes()
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		h.mu.Lock()
		defer h.mu.Unlock()
		key := r.Method + " " + r.URL.Path
		h.calls = append(h.calls, key)
		signed := r.Header.Get("Authorization")
		switch path := r.URL.Path; {
		case path == "/api/instance":
			if signed != "" {
				t.Error("the server check carried a credential")
			}
			at := h.claims
			if at == "" {
				at = "http://" + r.Host
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"product": "atlas", "protocol": 1, "url": at,
				"needsSetup": h.needsSetup, "features": json.RawMessage(h.features)})
		case strings.HasPrefix(path, "/api/auth"):
			body, ok := rt[r.Method+" "+strings.TrimPrefix(path, "/api/auth")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = io.WriteString(w, body)
		case key == "POST /ingest/workspaces/connect":
			_, _ = io.WriteString(w, `{"status":"connected","workspaceId":"ws_home","slug":"backend","reason":"fingerprint"}`)
		case key == "POST /ingest/ingest", r.Method == http.MethodPut:
			_, _ = io.WriteString(w, `{}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(h.Close)
	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.trap = append(h.trap, r.Method+" "+r.URL.Path)
		h.mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(trap.Close)
	for _, v := range []string{"AUTH", "INGEST", "WEB", "CHAT", "GATEWAY"} {
		t.Setenv("ATLAS_"+v+"_URL", trap.URL+"/"+strings.ToLower(v))
	}
	st := auth.Store{Dir: t.TempDir()}
	old := newAuth
	newAuth = func() (*auth.Auth, error) { return auth.NewWith(st, auth.NewClient(hosts.Auth())), nil }
	t.Cleanup(func() { newAuth = old })
	return h, st
}

// record puts one pending session in root's store.
func recordSession(t *testing.T, root string) {
	t.Helper()
	s, err := store.Open(root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	agent := "claude-code"
	if _, err := s.UpsertSession(context.Background(), store.SessionKey{WorkspaceID: root, Source: "acp", NativeID: "n-1"},
		&agent, nil, &root, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func pending(t *testing.T, root string) int64 {
	t.Helper()
	s, err := store.Open(root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c, err := s.OutboxCounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return c[store.SyncPending]
}

func TestASelfHostedAccountFromSignInToSync(t *testing.T) {
	h, st := newHomeServer(t)
	root := gitRepo(t)

	code, out, e := runCmd(t, "login", "--no-browser", "--server", h.URL+"/timeline")
	if code != 0 || !strings.Contains(out, "Server: "+h.URL) || !strings.Contains(out, "Ada Lovelace") {
		t.Fatalf("login: %d %s %s", code, out, e)
	}
	if raw, _ := os.ReadFile(st.Path()); strings.Contains(string(raw), "sessionToken") {
		t.Fatalf("an older CLI would send this token to Atlas Cloud:\n%s", raw)
	}

	if code, out, e = runCmd(t, "init", "--yes"); code != 0 {
		t.Fatalf("init: %d %s %s", code, out, e)
	}
	rec, err := store.RecordedServer(root)
	if err != nil || rec == nil || rec.URL == nil || *rec.URL != h.URL || rec.WorkspaceID != "ws_home" {
		t.Fatalf("record: %+v %v", rec, err)
	}

	recordSession(t, root)
	if pending(t, root) != 1 {
		t.Fatal("nothing to send")
	}
	if code, out, e = runCmd(t, "capture", "sync"); code != 0 || !strings.Contains(out, "Sent 1 row(s)") {
		t.Fatalf("sync: %d %s %s", code, out, e)
	}
	_, out, _ = runCmd(t, "status")
	if !strings.Contains(out, "Server:    "+h.URL) || !strings.Contains(out, "Binding:   "+hosts.Label(h.URL)+": Atlas / backend") || !strings.Contains(out, "Sync:      ok") {
		t.Errorf("status:\n%s", out)
	}
	if code, _, e := runCmd(t, "hooks", "extract", "--root", root, "--agent", "claude-code", "--session", "n-1", "--final"); code != 0 {
		t.Errorf("extract: %s", e)
	}
	if code, out, _ := runCmd(t, "logout"); code != 0 || !strings.Contains(out, "Signed out.") {
		t.Errorf("logout: %s", out)
	}
	if got := h.trapped(); len(got) != 0 {
		t.Errorf("Atlas Cloud heard %v", got)
	}
}

func TestAProjectOfAnotherServerIsParked(t *testing.T) {
	h, _ := newHomeServer(t)
	root := gitRepo(t)
	if code, _, e := runCmd(t, "login", "--no-browser", "--server", h.URL); code != 0 {
		t.Fatal(e)
	}
	if code, _, e := runCmd(t, "init", "--yes"); code != 0 {
		t.Fatal(e)
	}
	recordSession(t, root)
	// As if it had been bound to Atlas Cloud, in an organisation of the same id.
	if err := os.Remove(filepath.Join(root, ".atlas", "server.json")); err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{"sync", "retry"} {
		code, _, e := runCmd(t, "capture", verb)
		if code == 0 || !strings.Contains(e, "syncs to Atlas Cloud, and you are signed in to "+hosts.Label(h.URL)) {
			t.Errorf("%s: %d %s", verb, code, e)
		}
	}
	if _, out, _ := runCmd(t, "status"); !strings.Contains(out, "Sync:      parked: syncs to Atlas Cloud") {
		t.Errorf("status:\n%s", out)
	}
	if h.heard("POST /ingest/ingest") != 0 || len(h.trapped()) != 0 || pending(t, root) != 1 {
		t.Errorf("sent: %v %v", h.calls, h.trapped())
	}
}

func TestLoginNeverReplacesAnAccountOnAnotherServer(t *testing.T) {
	h, st := newHomeServer(t)
	if code, _, e := runCmd(t, "login", "--no-browser", "--server", h.URL); code != 0 {
		t.Fatal(e)
	}
	before, _ := os.ReadFile(st.Path())
	code, _, e := runCmd(t, "login", "--no-browser")
	if code == 0 || !strings.Contains(e, "you are signed in to "+hosts.Label(h.URL)) || !strings.Contains(e, "atlas-cli logout") {
		t.Errorf("%d %s", code, e)
	}
	if after, _ := os.ReadFile(st.Path()); string(after) != string(before) {
		t.Error("the session file changed")
	}
	if got := h.trapped(); len(got) != 0 {
		t.Errorf("Atlas Cloud heard %v", got)
	}
}

func TestLoginAsksNoCodeOfAServerThatIsNotReady(t *testing.T) {
	h, st := newHomeServer(t)
	try := func(says string, args ...string) {
		t.Helper()
		code, _, e := runCmd(t, append([]string{"login", "--no-browser"}, args...)...)
		if code == 0 || !strings.Contains(e, says) {
			t.Errorf("%v: %d %s", args, code, e)
		}
	}
	try("use https", "--server", "http://atlas.example.com")
	try("type the server's address", "--server", "")
	h.needsSetup = true
	try(h.URL+"/setup", "--server", h.URL)
	h.needsSetup, h.claims = false, "https://atlas.example.com"
	try("pass --server https://atlas.example.com", "--server", h.URL)
	h.claims, h.features = "", `{"sync":false}`
	if h.heard("POST /api/auth/device/code") != 0 {
		t.Error("a code was asked for")
	}
	if _, ok := st.Load(); ok {
		t.Error("a session was written")
	}

	// A server without sync takes no Project.
	gitRepo(t)
	if code, _, e := runCmd(t, "login", "--no-browser", "--server", h.URL); code != 0 {
		t.Fatal(e)
	}
	if code, _, e := runCmd(t, "init", "--yes"); code == 0 || !strings.Contains(e, "does not sync Projects") {
		t.Errorf("init: %d %s", code, e)
	}
}

func TestOnlyTheServersOwnPageIsOpenedUnasked(t *testing.T) {
	home := hosts.Server{URL: "http://localhost:8000"}
	for page, want := range map[string]bool{
		"http://localhost:8000/device":       true,
		"http://localhost:9000/device":       false,
		"https://evil.example/device":        false,
		"http://localhost:8000@evil.example": false,
		"file:///etc/passwd":                 false,
		"javascript:alert(1)":                false,
	} {
		if got := mayOpen(home, page); got != want {
			t.Errorf("%s: %v", page, got)
		}
	}
	if !mayOpen(hosts.Cloud, "https://app.tryatlas.cc/device") || mayOpen(hosts.Cloud, "file:///etc/passwd") {
		t.Error("Atlas Cloud's page opens, and nothing that is not a web page")
	}
}
