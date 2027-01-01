package auth

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/tryatlas/cli/internal/hosts"
	"github.com/tryatlas/cli/internal/servercheck"
	"github.com/tryatlas/cli/internal/timefmt"
)

// ErrSignedOut means there is no usable session file.
var ErrSignedOut = errors.New("not signed in; run atlas-cli login (with --server <address> for a local server)")

// OtherAccountError refuses a sign-in that would replace the account on
// another server: the session file holds one, and the desktop app shares it.
type OtherAccountError struct{ Current, Next hosts.Server }

func (e *OtherAccountError) Error() string {
	return fmt.Sprintf("you are signed in to %s, and signing in to %s here would replace that account. "+
		"Switch accounts in the Atlas app, or sign out first with atlas-cli logout", e.Current.Label(), e.Next.Label())
}

// Auth ties the session file to the server that issued what is in it.
type Auth struct {
	Store  Store
	Client *Client // Atlas Cloud's auth host; For picks the one a session needs

	clk clock
	mu  sync.Mutex // serialises load → modify → save, and guards acc
	acc *Account   // the last one handed out, for its cached JWT
}

// New uses the desktop's session file and the configured auth host.
func New() (*Auth, error) {
	st, err := DefaultStore()
	if err != nil {
		return nil, err
	}
	return &Auth{Store: st, Client: NewClient(hosts.Auth()), clk: realClock}, nil
}

// NewWith uses the given store and Atlas Cloud client (tests, other profiles).
func NewWith(st Store, c *Client) *Auth {
	return &Auth{Store: st, Client: c, clk: realClock}
}

// For is the auth client of srv, and the only one a credential from srv may
// go through.
func (a *Auth) For(srv hosts.Server) *Client {
	if srv.SelfHosted() {
		return NewClient(srv.Auth())
	}
	return a.Client
}

// Session returns the stored session, or ErrSignedOut.
func (a *Auth) Session() (*Session, error) {
	s, ok := a.Store.Load()
	if !ok {
		return nil, ErrSignedOut
	}
	return s, nil
}

// MayLogin reports whether a sign-in at srv may go ahead: an account on
// another server is never replaced behind a person's back.
func (a *Auth) MayLogin(srv hosts.Server) error {
	if cur, ok := a.Store.Load(); ok && !cur.Server.Same(srv) {
		return &OtherAccountError{Current: cur.Server, Next: srv}
	}
	return nil
}

// Login runs the device grant at srv, writes the session file the way the
// desktop does (identity and pin cleared), then fetches the identity. A
// failure after the token is written never touches the credential.
func (a *Auth) Login(ctx context.Context, srv hosts.Server, show func(Prompt)) (*Session, error) {
	if err := a.MayLogin(srv); err != nil {
		return nil, err
	}
	c := a.For(srv)
	token, err := runGrant(ctx, c, a.clk, show)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	// Asked again: the app may have changed accounts while the code waited.
	var old string
	if err = a.MayLogin(srv); err == nil {
		if cur, ok := a.Store.Load(); ok && cur.SessionToken != token {
			old = cur.SessionToken
		}
		err = a.Store.Save(freshSession(srv, token, timefmt.RFC3339(a.clk.now())))
	}
	a.mu.Unlock()
	if err != nil {
		c.SignOut(ctx, token) // nothing will ever use it
		return nil, err
	}
	if old != "" {
		// The session this sign-in replaced, revoked at its own server once
		// the new one is saved (contract A5). Best effort.
		c.SignOut(ctx, old)
	}
	s, _ := a.Refresh(ctx)
	if s == nil {
		s, _ = a.Store.Load()
	}
	return s, nil
}

// clear deletes the session file if it still holds the credential s was
// refused with: another program may have signed in since.
func (a *Auth) clear(s *Session) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if cur, ok := a.Store.Load(); ok && cur.sameCredential(s) {
		_ = a.Store.Clear()
	}
}

// Refresh fetches the profile, the organisation list and the roles from a
// fresh JWT, and rewrites the identity (evidence-auth.md §8 "After sign-in").
// A self-hosted server is asked again what it has.
// Failures keep what is stored; only a 401 from GET /token clears the session.
func (a *Auth) Refresh(ctx context.Context) (*Session, error) {
	s, err := a.Session()
	if err != nil {
		return nil, err
	}
	token, c := s.SessionToken, a.For(s.Server)

	profile, profErr := c.GetSession(ctx, token)
	listing, listErr := c.ListOrgs(ctx, token)
	jwt, jwtErr := c.MintJWT(ctx, token)
	if IsRejected(jwtErr) {
		a.clear(s)
		return nil, ErrSignedOut
	}
	features := s.Server.Features
	if s.Server.SelfHosted() && jwtErr == nil {
		found, err := servercheck.Fetch(ctx, s.Server.URL)
		if at, aerr := hosts.ParseAddress(found.URL); err == nil && aerr == nil && at == s.Server.URL {
			features = found.Features
		}
	}
	claims, claimsOK := Claims{}, false
	if jwtErr == nil {
		claims, claimsOK = ParseClaims(jwt)
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	// Re-read after the network calls: a sign-out that happened meanwhile wins,
	// and a newer token written by the desktop is not overwritten.
	cur, ok := a.Store.Load()
	if !ok || !cur.sameCredential(s) {
		return cur, nil
	}
	cur.Server.Features = features
	id := mergeIdentity(cur, profile, profErr == nil, listing, listErr == nil, claims, claimsOK)
	if id == nil {
		return cur, firstErr(profErr, listErr, jwtErr)
	}
	cur.Identity = id
	if err := a.Store.Save(cur); err != nil {
		return nil, err
	}
	return cur, firstErr(profErr, listErr, jwtErr)
}

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

// mergeIdentity builds the new identity from what was fetched and what was
// stored. It returns nil when there is no identity to write (no profile yet).
func mergeIdentity(cur *Session, profile *Profile, profOK bool, listing []OrgListing, listOK bool, claims Claims, claimsOK bool) *Identity {
	old := cur.Identity
	var id Identity
	switch {
	case profOK && profile != nil:
		id = Identity{ID: profile.UserID, Name: profile.Name, Email: profile.Email, AvatarURL: profile.Image}
		if old != nil {
			id.extra = old.extra
			// The avatar file is the desktop's cache; keep it while the URL is unchanged.
			if eqPtr(old.AvatarURL, profile.Image) {
				id.AvatarPath = old.AvatarPath
			}
		}
	case old != nil:
		id = *old
	default:
		return nil
	}

	// Organisations: names from the list, roles from the JWT claim. A failed
	// list keeps the stored one; an unreadable JWT keeps the stored roles.
	id.Orgs = nil
	if old != nil {
		id.Orgs = old.Orgs
	}
	if listOK {
		prevRole := map[string]*Role{}
		if old != nil && old.Orgs != nil {
			for _, o := range *old.Orgs {
				prevRole[o.ID] = o.Role
			}
		}
		orgs := make([]Org, 0, len(listing))
		for _, l := range listing {
			o := Org{ID: l.ID, Name: l.Name}
			if claimsOK {
				if r, ok := claims.Orgs[l.ID]; ok {
					o.Role = parseRole(r)
				}
			} else {
				o.Role = prevRole[l.ID]
			}
			orgs = append(orgs, o)
		}
		id.Orgs = &orgs
	} else if claimsOK && id.Orgs != nil {
		orgs := append([]Org(nil), *id.Orgs...)
		for i := range orgs {
			if r, ok := claims.Orgs[orgs[i].ID]; ok {
				orgs[i].Role = parseRole(r)
			} else {
				orgs[i].Role = nil
			}
		}
		id.Orgs = &orgs
	}

	// Active org: a choice already made (or pinned) is kept; the web's
	// activeOrganizationId only seeds a session that never chose.
	switch {
	case old != nil && old.ActiveOrgID != nil:
		id.ActiveOrgID = old.ActiveOrgID
	case cur.PinnedOrg != nil:
		id.ActiveOrgID = cur.PinnedOrg.OrgID
	case profOK && profile != nil:
		id.ActiveOrgID = profile.ActiveOrganizationID
	default:
		id.ActiveOrgID = nil
	}
	return &id
}

func eqPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// SetActiveOrg pins the organisation locally (pinnedOrg and
// identity.activeOrgId). The server is not told. orgID "" pins "none".
func (a *Auth) SetActiveOrg(orgID string) (*Session, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.Store.Load()
	if !ok {
		return nil, ErrSignedOut
	}
	var id *string
	if orgID != "" {
		id = &orgID
	}
	pin := Pin{OrgID: id}
	if s.PinnedOrg != nil {
		pin.extra = s.PinnedOrg.extra
	}
	s.PinnedOrg = &pin
	if s.Identity != nil {
		s.Identity.ActiveOrgID = id
	}
	return s, a.Store.Save(s)
}

// Logout deletes the local file (and the desktop's avatar cache file) first,
// then revokes the session on the server once. It reports whether the server
// confirmed; false means the server session may outlive the local one. A file
// this CLI cannot read is left alone, like everywhere else: it may be a
// sign-in a newer program wrote, and deleting it would revoke nothing.
func (a *Auth) Logout(ctx context.Context) (bool, error) {
	a.mu.Lock()
	s, ok := a.Store.Load()
	if !ok {
		a.mu.Unlock()
		return false, ErrSignedOut
	}
	err := a.Store.Clear()
	if s.Identity != nil && s.Identity.AvatarPath != nil {
		removeAvatar(a.Store.Dir, *s.Identity.AvatarPath)
	}
	a.mu.Unlock()
	if err != nil {
		return false, err
	}
	return a.For(s.Server).SignOut(ctx, s.SessionToken), nil
}

// removeAvatar deletes an avatar-*.ext file only if it sits in dir.
func removeAvatar(dir, path string) {
	if filepath.Dir(path) != filepath.Clean(dir) || !strings.HasPrefix(filepath.Base(path), "avatar-") {
		return
	}
	_ = os.Remove(path)
}

// Account is a session as of one read: who is asking, and the one server the
// tokens are for. Its tokens stay with that server when the file changes, so
// work begun under one account never goes out under the next.
type Account struct {
	Server hosts.Server
	// Orgs are the ids of the organisations the account is in, by the stored
	// identity; nil when they are not known.
	Orgs   []string
	Tokens *TokenSource

	session *Session
}

// Account reads the session file, or ErrSignedOut.
func (a *Auth) Account() (*Account, error) {
	s, err := a.Session()
	if err != nil {
		return nil, err
	}
	return a.AccountOf(s), nil
}

// AccountOf is the account of a session already read. The JWT cached for the
// same credential carries over.
func (a *Auth) AccountOf(s *Session) *Account {
	acc := &Account{Server: s.Server, Orgs: s.OrgIDs(), session: s}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.acc != nil && a.acc.session.sameCredential(s) {
		acc.Tokens = a.acc.Tokens
	} else {
		acc.Tokens = a.tokens(s)
	}
	a.acc = acc
	return acc
}

// tokens mints access JWTs with s's credential, at s's server. A 401 on GET
// /token clears the session.
func (a *Auth) tokens(s *Session) *TokenSource {
	c := a.For(s.Server)
	return NewTokenSource(func(ctx context.Context) (string, error) {
		jwt, err := c.MintJWT(ctx, s.SessionToken)
		if IsRejected(err) {
			a.clear(s)
			return "", ErrSignedOut
		}
		return jwt, err
	})
}
