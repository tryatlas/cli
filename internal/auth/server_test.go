package auth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/tryatlas/cli/internal/hosts"
)

// As the desktop writes a self-hosted session (the client contract, A5).
const hostedFile = `{
  "server": {
    "url": "http://localhost:8000",
    "token": "tok-h",
    "features": {
      "axis": true,
      "chat": false,
      "limits": {
        "seats": 5
      },
      "sync": true
    },
    "nickname": "office"
  },
  "savedAt": "2026-12-27T10:00:00+00:00",
  "identity": null,
  "pinnedOrg": null,
  "theme": "dark"
}`

func TestASelfHostedFileRoundTripsByteForByte(t *testing.T) {
	var s Session
	if err := json.Unmarshal([]byte(hostedFile), &s); err != nil {
		t.Fatal(err)
	}
	if s.SessionToken != "tok-h" || s.Server.URL != "http://localhost:8000" || !s.Server.Has("sync") || s.Server.Has("chat") || s.Server.Has("limits") {
		t.Fatalf("%+v", s)
	}
	if got, _ := s.encode(); string(got) != hostedFile {
		t.Fatalf("round trip differs\n got:\n%s\nwant:\n%s", got, hostedFile)
	}
	fresh, _ := freshSession(hosts.Server{URL: "http://localhost:8000"}, "t", "s").encode()
	if strings.Contains(string(fresh), "sessionToken") || !strings.Contains(string(fresh), `"features": {}`) {
		t.Fatalf("an older CLI must read this as signed out:\n%s", fresh)
	}
}

func TestADamagedFileIsSignedOutAndLeftAlone(t *testing.T) {
	st := Store{Dir: t.TempDir()}
	for name, body := range map[string]string{
		"both":             `{"sessionToken":"a","server":{"url":"http://localhost:8000","token":"b"},"savedAt":"s"}`,
		"neither":          `{"savedAt":"s"}`,
		"both, one empty":  `{"sessionToken":"","server":{"url":"http://localhost:8000","token":"b"},"savedAt":"s"}`,
		"no token":         `{"server":{"url":"http://localhost:8000"},"savedAt":"s"}`,
		"no address":       `{"server":{"token":"b"},"savedAt":"s"}`,
		"unusable address": `{"server":{"url":"http://evil.example","token":"b"},"savedAt":"s"}`,
		"not an origin":    `{"server":{"url":"http://localhost:8000/x","token":"b"},"savedAt":"s"}`,
	} {
		if err := os.WriteFile(st.Path(), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if s, ok := st.Load(); ok {
			t.Errorf("%s: read as %+v", name, s)
		}
		if _, err := os.Stat(st.Path()); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	_ = os.WriteFile(st.Path(), []byte(`{"sessionToken":null,"server":{"url":"http://localhost:8000","token":"b"},"savedAt":"s"}`), 0o600)
	if _, ok := st.Load(); !ok {
		t.Error("a null sessionToken is no sessionToken")
	}
}

// hostedAuth is a self-hosted server beside an Atlas Cloud that must hear
// nothing.
func hostedAuth(t *testing.T) (a *Auth, home, cloud *fakeAuth, srv hosts.Server) {
	t.Helper()
	a, cloud, _ = newTestAuth(t)
	home, hs := newFakeAuth(t)
	serveIdentity(home)
	home.on("GET /token", 200, `{"token":"`+jwtWith(`{"orgs":{"org_1":"admin"}}`)+`"}`)
	home.on("POST /device/code", 200, deviceCodeBody)
	home.on("POST /device/token", 200, `{"access_token":"tok-h"}`)
	home.on("POST /sign-out", 200, `{}`)
	home.on("GET /api/instance", 200, `{"product":"atlas","protocol":1,"url":"`+hs.URL+`","features":{"sync":true,"groups":true}}`)
	return a, home, cloud, hosts.Server{URL: hs.URL, Features: map[string]bool{"sync": true}}
}

func TestACredentialGoesOnlyToTheServerThatIssuedIt(t *testing.T) {
	a, home, cloud, srv := hostedAuth(t)
	ctx := context.Background()
	s, err := a.Login(ctx, srv, func(Prompt) {})
	if err != nil || s == nil || !s.Server.Same(srv) || s.Identity == nil {
		t.Fatalf("%+v %v", s, err)
	}
	if !s.Server.Has("groups") {
		t.Error("a refresh asks the server again what it has")
	}
	acc, err := a.Account()
	if err != nil || !acc.Server.Same(srv) || len(acc.Orgs) == 0 {
		t.Fatalf("%+v %v", acc, err)
	}
	if _, err := acc.Tokens.Token(ctx); err != nil {
		t.Fatal(err)
	}
	if home.bearers["GET /token"] != "Bearer tok-h" {
		t.Errorf("bearer %q", home.bearers["GET /token"])
	}
	if home.bearers["GET /api/instance"] != "" {
		t.Error("the server check carried a credential")
	}
	if ok, err := a.Logout(ctx); !ok || err != nil || home.count("POST /sign-out") != 1 {
		t.Errorf("logout %v %v", ok, err)
	}
	if len(cloud.calls) != 0 {
		t.Errorf("Atlas Cloud heard %v", cloud.calls)
	}
}

func TestSigningInNeverReplacesAnAccountOnAnotherServer(t *testing.T) {
	a, home, cloud, srv := hostedAuth(t)
	_ = a.Store.Save(freshSession(srv, "tok-h", "s"))
	var other *OtherAccountError
	if _, err := a.Login(context.Background(), hosts.Cloud, func(Prompt) {}); !errors.As(err, &other) {
		t.Fatalf("err = %v", err)
	}
	if len(cloud.calls) != 0 {
		t.Errorf("a code was asked for: %v", cloud.calls)
	}

	// The app changes accounts while the code waits for approval.
	_ = a.Store.Clear()
	home.handlers["POST /device/token"] = func(w http.ResponseWriter, _ *http.Request) {
		_ = a.Store.Save(freshSession(hosts.Cloud, "cloud-tok", "s"))
		_, _ = io.WriteString(w, `{"access_token":"tok-new"}`)
	}
	if _, err := a.Login(context.Background(), srv, func(Prompt) {}); !errors.As(err, &other) {
		t.Fatalf("err = %v", err)
	}
	if s, ok := a.Store.Load(); !ok || s.SessionToken != "cloud-tok" {
		t.Errorf("%+v", s)
	}
	if home.bearers["POST /sign-out"] != "Bearer tok-new" {
		t.Error("the session nobody will use was left open")
	}
}

func TestWorkBegunUnderOneAccountStaysThere(t *testing.T) {
	a, home, cloud, srv := hostedAuth(t)
	_ = a.Store.Save(freshSession(srv, "tok-h", "s"))
	before, _ := a.Account()
	cloud.on("GET /token", 200, `{"token":"`+jwtWith(`{"orgs":{}}`)+`"}`)
	_ = a.Store.Save(freshSession(hosts.Cloud, "cloud-tok", "s"))
	after, _ := a.Account()
	if _, err := before.Tokens.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	if home.count("GET /token") != 1 || cloud.count("GET /token") != 0 {
		t.Error("the old account's token was minted at the new server")
	}
	if _, err := after.Tokens.Token(context.Background()); err != nil || cloud.bearers["GET /token"] != "Bearer cloud-tok" {
		t.Errorf("%v %q", err, cloud.bearers["GET /token"])
	}

	// A late 401 for the old session must not sign the new one out.
	home.on("GET /token", 401, ``)
	before.Tokens.Invalidate()
	if _, err := before.Tokens.Token(context.Background()); !errors.Is(err, ErrSignedOut) {
		t.Errorf("err = %v", err)
	}
	if _, ok := a.Store.Load(); !ok {
		t.Error("a 401 for one session cleared another")
	}
}

func TestTheCachedTokenOutlivesAReread(t *testing.T) {
	a, home, _, srv := hostedAuth(t)
	_ = a.Store.Save(freshSession(srv, "tok-h", "s"))
	for range 3 {
		acc, err := a.Account()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := acc.Tokens.Token(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if n := home.count("GET /token"); n != 1 {
		t.Errorf("minted %d times", n)
	}
}

func TestLogoutLeavesAFileItCannotRead(t *testing.T) {
	a, f, _ := newTestAuth(t)
	body := []byte(`{"sessionToken":"a","server":{"url":"http://localhost:8000","token":"b"},"savedAt":"s"}`)
	if err := os.WriteFile(a.Store.Path(), body, 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := a.Logout(context.Background()); ok || !errors.Is(err, ErrSignedOut) {
		t.Fatalf("%v %v", ok, err)
	}
	if got, _ := os.ReadFile(a.Store.Path()); string(got) != string(body) {
		t.Errorf("the file was touched: %q", got)
	}
	if n := f.count("POST /sign-out"); n != 0 {
		t.Errorf("sign-out sent %d times", n)
	}
}

func TestARepeatSignInRevokesTheSessionItReplaces(t *testing.T) {
	a, f, _ := newTestAuth(t)
	_ = a.Store.Save(freshSession(hosts.Cloud, "old-tok", "s"))
	f.on("POST /device/code", 200, deviceCodeBody)
	f.polls = []func(http.ResponseWriter){jsonResp(200, `{"access_token":"new-tok","token_type":"Bearer"}`)}
	serveIdentity(f)
	f.handlers["POST /sign-out"] = func(w http.ResponseWriter, _ *http.Request) {
		if s, ok := a.Store.Load(); !ok || s.SessionToken != "new-tok" {
			t.Error("the old session was revoked before the new one was saved")
		}
		w.WriteHeader(200)
	}
	if _, err := a.Login(context.Background(), hosts.Cloud, func(Prompt) {}); err != nil {
		t.Fatal(err)
	}
	if n := f.count("POST /sign-out"); n != 1 || f.bearers["POST /sign-out"] != "Bearer old-tok" {
		t.Errorf("sign-out sent %d time(s) as %q", n, f.bearers["POST /sign-out"])
	}
	if s, ok := a.Store.Load(); !ok || s.SessionToken != "new-tok" {
		t.Errorf("%+v %v", s, ok)
	}
}
