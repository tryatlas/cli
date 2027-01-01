package main

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/tryatlas/cli/internal/auth"
	"github.com/tryatlas/cli/internal/capture/store"
	capsync "github.com/tryatlas/cli/internal/capture/sync"
	"github.com/tryatlas/cli/internal/hosts"
)

// Every address comes from the signed-in account (ADR-0019): nothing here
// reads a token from one place and an address from another.

// reaskEvery bounds how often a background drain asks a server for the
// organisations it does not know.
const reaskEvery = 5 * time.Minute

// connector gives the drain the account that is signed in now.
type connector struct {
	a *auth.Auth // nil when no session file can be opened

	mu    sync.Mutex
	asked time.Time
}

func newConnector() *connector {
	a, err := newAuth()
	if err != nil {
		return &connector{}
	}
	return &connector{a: a}
}

// client is the drain client of the signed-in account as the session file has
// it, or nil when nobody is signed in.
func (c *connector) client() *capsync.Client {
	if c.a == nil {
		return nil
	}
	acc, err := c.a.Account()
	if err != nil {
		return nil
	}
	return capsync.NewClient(acc.Server.Ingest(), acc.Tokens, store.Sender{Server: acc.Server, Orgs: acc.Orgs})
}

// connect is client for a drain in the background: organisations that are not
// known yet are asked for, now and then, since nobody is there to do it.
func (c *connector) connect(ctx context.Context) *capsync.Client {
	got := c.client()
	if got == nil || got.Sender.Orgs != nil {
		return got
	}
	c.mu.Lock()
	due := time.Since(c.asked) > reaskEvery
	if due {
		c.asked = time.Now()
	}
	c.mu.Unlock()
	if !due {
		return got
	}
	_, _ = c.a.Refresh(ctx)
	return c.client()
}

// mayBind reports whether the signed-in account's server takes Projects.
func mayBind(s *auth.Session) error {
	if !s.Server.Has(hosts.FeatureSync) {
		return fmt.Errorf("%s does not sync Projects; atlas-cli init --local keeps this one on this machine", s.Server.Label())
	}
	return nil
}

// onServerOf refuses work on the cloud Projects of the workspace folder ws
// while signed in to another server than the one it syncs to: ids there mean
// nothing here.
func onServerOf(ws string, s *auth.Session) error {
	home, err := store.HomeOf(ws)
	if err != nil {
		return fmt.Errorf("the workspace's record of where it syncs is unreadable (%w); atlas-cli init in %s binds it again", err, ws)
	}
	if home != s.Server.URL {
		return fmt.Errorf("the workspace syncs to %s, and you are signed in to %s", hosts.Label(home), s.Server.Label())
	}
	return nil
}
