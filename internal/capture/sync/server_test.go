package sync

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tryatlas/cli/internal/capture/store"
	"github.com/tryatlas/cli/internal/hosts"
)

func TestAParkedProjectSendsNothingAndChangesNothing(t *testing.T) {
	st, _ := cloudStore(t) // bound to Atlas Cloud
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer srv.Close()
	before := counts(t, st)
	tk := &tokens{}
	c := NewClient(srv.URL, tk, store.Sender{Server: hosts.Server{URL: srv.URL, Features: map[string]bool{"sync": true}}, Orgs: []string{"org-1"}})
	rep, err := Drain(context.Background(), c, st, time.Minute, time.Now)
	if err != nil || rep.Outcome != Parked || rep.Reason == "" || rep.Outcome.String() != "parked" {
		t.Fatalf("%+v %v", rep, err)
	}
	if after := counts(t, st); hits != 0 || after["pending"] != before["pending"] || after["failed"] != 0 {
		t.Errorf("%d requests, %v then %v", hits, before, after)
	}
	if rep, _ := Drain(context.Background(), nil, st, time.Minute, time.Now); rep.Outcome != SignedOut {
		t.Errorf("nobody signed in: %+v", rep)
	}
}

func TestAWrongProxyNeverFailsARow(t *testing.T) {
	// A redirect to another origin is not followed, so it counts too.
	for _, code := range []int{http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusTemporaryRedirect} {
		st, _ := cloudStore(t)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				w.Header().Set("Location", "http://127.0.0.1:1/elsewhere")
				w.WriteHeader(code)
			}
		}))
		defer srv.Close()
		home := hosts.Server{URL: srv.URL, Features: map[string]bool{"sync": true}}
		if err := st.BindCloud(context.Background(), home, store.Binding{WorkspaceID: st.Root, Root: st.Root, Enabled: true,
			OrgID: ptr("org-1"), RemoteWorkspaceID: ptr("ws-1")}, t0); err != nil {
			t.Fatal(err)
		}
		before := counts(t, st)
		rep, err := Drain(context.Background(), NewClient(srv.URL, &tokens{}, store.Sender{Server: home, Orgs: []string{"org-1"}}), st, time.Minute, time.Now)
		after := counts(t, st)
		if err != nil || rep.Outcome != Offline || after["failed"] != 0 || before["pending"] == 0 || after["pending"] != before["pending"] {
			t.Errorf("%d: %+v %v, %v then %v", code, rep, err, before, after)
		}
	}
}

func TestARunnerFollowsAChangeOfAccount(t *testing.T) {
	st, _ := cloudStore(t)
	f := &fake{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	asked := 0
	r := NewRunner(func(context.Context) *Client {
		asked++
		by := store.Sender{Orgs: []string{"org-1"}}
		if asked == 1 {
			by.Server = hosts.Server{URL: "http://localhost:1", Features: map[string]bool{"sync": true}}
		}
		return NewClient(srv.URL, &tokens{}, by)
	}, st)
	ctx, cancel := context.WithCancel(context.Background())
	var seen []Outcome
	r.OnPass = func(rep Report, _ error) {
		if seen = append(seen, rep.Outcome); len(seen) == 1 {
			r.Force()
			return
		}
		cancel()
	}
	r.Run(ctx)
	if len(seen) != 2 || seen[0] != Parked || seen[1] != Done {
		t.Errorf("%v", seen)
	}
}
