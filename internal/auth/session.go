package auth

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"

	"github.com/tryatlas/cli/internal/hosts"
)

// Identifier is the desktop's bundle identifier. Its config directory holds the
// session file the CLI shares with the app (SPEC §3.5).
const Identifier = "dev.atlas.ide"

const (
	sessionFile = "atlas-session.json"
	sessionTemp = "atlas-session.tmp" // path.with_extension("tmp")
)

// Role is an organisation role. Unknown server values decode to nil.
type Role string

// The four roles, highest privilege first. "Owner" is not a role.
const (
	RoleAdmin        Role = "admin"
	RoleProductOwner Role = "product_owner"
	RoleDeveloper    Role = "developer"
	RoleMember       Role = "member"
)

func parseRole(s string) *Role {
	switch r := Role(s); r {
	case RoleAdmin, RoleProductOwner, RoleDeveloper, RoleMember:
		return &r
	}
	return nil
}

// Org is one organisation the user belongs to.
type Org struct {
	ID   string
	Name string
	Role *Role
}

// Identity is the signed-in user as last fetched. Orgs nil means unknown; an
// empty slice means known to be none. The two must never be collapsed.
type Identity struct {
	ID          string
	Name        string
	Email       string
	AvatarURL   *string
	AvatarPath  *string
	Orgs        *[]Org
	ActiveOrgID *string

	extra map[string]json.RawMessage
}

// Pin is the explicit organisation choice. OrgID nil is an explicit "none".
type Pin struct {
	OrgID *string

	extra map[string]json.RawMessage
}

// Session is atlas-session.json. Fields a newer desktop writes are kept
// across a rewrite.
//
// Two shapes on disk (the client contract, A5). An Atlas Cloud session has a
// "sessionToken". A self-hosted one has a "server" block holding its token and
// no "sessionToken", so a CLI or an app from before self-hosting reads the
// file as signed out instead of sending that token to Atlas Cloud.
type Session struct {
	// Server issued SessionToken, and is the only one it may be sent to.
	Server       hosts.Server
	SessionToken string
	SavedAt      string
	Identity     *Identity
	PinnedOrg    *Pin

	extra         map[string]json.RawMessage
	serverExtra   map[string]json.RawMessage
	featuresExtra map[string]json.RawMessage // features that are neither yes nor no
}

func freshSession(srv hosts.Server, token, savedAt string) *Session {
	return &Session{Server: srv, SessionToken: token, SavedAt: savedAt}
}

// sameCredential reports one token at one server.
func (s *Session) sameCredential(o *Session) bool {
	return s.SessionToken == o.SessionToken && s.Server.Same(o.Server)
}

// ActiveOrgID resolves the active organisation: identity.activeOrgId when it
// is in orgs, else the first org, else none (evidence-auth.md §6.1).
func (s *Session) ActiveOrgID() string {
	if s.Identity == nil || s.Identity.Orgs == nil {
		return ""
	}
	orgs := *s.Identity.Orgs
	if a := s.Identity.ActiveOrgID; a != nil {
		for _, o := range orgs {
			if o.ID == *a {
				return o.ID
			}
		}
	}
	if len(orgs) > 0 {
		return orgs[0].ID
	}
	return ""
}

// OrgIDs are the organisations the account is in, by the stored identity; nil
// when they are not known.
func (s *Session) OrgIDs() []string {
	if s.Identity == nil || s.Identity.Orgs == nil {
		return nil
	}
	ids := []string{}
	for _, o := range *s.Identity.Orgs {
		ids = append(ids, o.ID)
	}
	return ids
}

// ── JSON ─────────────────────────────────────────────────────────────────────

// field is one key of an object written in a fixed order.
type field struct {
	key string
	val any
}

// object marshals its fields in order, then the extras sorted by key.
type object struct {
	fields []field
	extra  map[string]json.RawMessage
}

func (o object) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	out := []byte{'{'}
	write := func(k string, v any) error {
		if len(out) > 1 {
			out = append(out, ',')
		}
		b.Reset()
		if err := enc.Encode(k); err != nil {
			return err
		}
		out = append(out, bytes.TrimRight(b.Bytes(), "\n")...)
		out = append(out, ':')
		b.Reset()
		if err := enc.Encode(v); err != nil {
			return err
		}
		out = append(out, bytes.TrimRight(b.Bytes(), "\n")...)
		return nil
	}
	for _, f := range o.fields {
		if err := write(f.key, f.val); err != nil {
			return nil, err
		}
	}
	keys := make([]string, 0, len(o.extra))
	for k := range o.extra {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if err := write(k, o.extra[k]); err != nil {
			return nil, err
		}
	}
	return append(out, '}'), nil
}

// MarshalJSON writes the desktop's field order.
func (o Org) MarshalJSON() ([]byte, error) {
	return object{fields: []field{{"id", o.ID}, {"name", o.Name}, {"role", o.Role}}}.MarshalJSON()
}

// UnmarshalJSON reads the desktop's shape, keeping unknown fields.
func (o *Org) UnmarshalJSON(b []byte) error {
	var raw struct {
		ID   string  `json:"id"`
		Name string  `json:"name"`
		Role *string `json:"role"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	o.ID, o.Name = raw.ID, raw.Name
	o.Role = nil
	if raw.Role != nil {
		o.Role = parseRole(*raw.Role)
	}
	return nil
}

var identityKeys = []string{"id", "name", "email", "avatarUrl", "avatarPath", "orgs", "activeOrgId"}

// MarshalJSON writes the desktop's field order.
func (id Identity) MarshalJSON() ([]byte, error) {
	var orgs any // nil → null; a non-nil empty slice → []
	if id.Orgs != nil {
		list := *id.Orgs
		if list == nil {
			list = []Org{}
		}
		orgs = list
	}
	return object{fields: []field{
		{"id", id.ID}, {"name", id.Name}, {"email", id.Email},
		{"avatarUrl", id.AvatarURL}, {"avatarPath", id.AvatarPath},
		{"orgs", orgs}, {"activeOrgId", id.ActiveOrgID},
	}, extra: id.extra}.MarshalJSON()
}

// UnmarshalJSON reads the desktop's shape, keeping unknown fields.
func (id *Identity) UnmarshalJSON(b []byte) error {
	var raw struct {
		ID          string  `json:"id"`
		Name        string  `json:"name"`
		Email       string  `json:"email"`
		AvatarURL   *string `json:"avatarUrl"`
		AvatarPath  *string `json:"avatarPath"`
		Orgs        *[]Org  `json:"orgs"`
		ActiveOrgID *string `json:"activeOrgId"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	extra, err := extras(b, identityKeys)
	if err != nil {
		return err
	}
	*id = Identity{ID: raw.ID, Name: raw.Name, Email: raw.Email, AvatarURL: raw.AvatarURL,
		AvatarPath: raw.AvatarPath, Orgs: raw.Orgs, ActiveOrgID: raw.ActiveOrgID, extra: extra}
	return nil
}

// MarshalJSON writes the desktop's field order.
func (p Pin) MarshalJSON() ([]byte, error) {
	return object{fields: []field{{"orgId", p.OrgID}}, extra: p.extra}.MarshalJSON()
}

// UnmarshalJSON reads the desktop's shape, keeping unknown fields.
func (p *Pin) UnmarshalJSON(b []byte) error {
	var raw struct {
		OrgID *string `json:"orgId"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	extra, err := extras(b, []string{"orgId"})
	if err != nil {
		return err
	}
	*p = Pin{OrgID: raw.OrgID, extra: extra}
	return nil
}

var (
	sessionKeys = []string{"sessionToken", "server", "savedAt", "identity", "pinnedOrg"}
	serverKeys  = []string{"url", "token", "features"}
)

// MarshalJSON writes the desktop's field order.
func (s Session) MarshalJSON() ([]byte, error) {
	credential := field{"sessionToken", s.SessionToken}
	if s.Server.SelfHosted() {
		features := maps.Clone(s.featuresExtra)
		if features == nil {
			features = map[string]json.RawMessage{}
		}
		for name, on := range s.Server.Features { // what the server has since said of a feature wins
			features[name] = json.RawMessage(strconv.FormatBool(on))
		}
		credential = field{"server", object{fields: []field{
			{"url", s.Server.URL}, {"token", s.SessionToken}, {"features", object{extra: features}},
		}, extra: s.serverExtra}}
	}
	return object{fields: []field{
		credential, {"savedAt", s.SavedAt},
		{"identity", s.Identity}, {"pinnedOrg", s.PinnedOrg},
	}, extra: s.extra}.MarshalJSON()
}

// UnmarshalJSON reads the desktop's shape, keeping unknown fields.
func (s *Session) UnmarshalJSON(b []byte) error {
	var raw struct {
		SessionToken *string         `json:"sessionToken"`
		Server       json.RawMessage `json:"server"`
		SavedAt      *string         `json:"savedAt"`
		Identity     *Identity       `json:"identity"`
		PinnedOrg    *Pin            `json:"pinnedOrg"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	if raw.SavedAt == nil {
		return errors.New("session file: savedAt is required")
	}
	out := Session{SavedAt: *raw.SavedAt, Identity: raw.Identity, PinnedOrg: raw.PinnedOrg}
	hosted := len(raw.Server) > 0 && string(raw.Server) != "null"
	switch {
	case hosted && raw.SessionToken == nil:
		if err := out.readServer(raw.Server); err != nil {
			return err
		}
	case !hosted && raw.SessionToken != nil:
		out.SessionToken = *raw.SessionToken
	default: // both, or neither: there is no telling whose token this is
		return errors.New("session file: it does not say which server it is for")
	}
	var err error
	if out.extra, err = extras(b, sessionKeys); err != nil {
		return err
	}
	*s = out
	return nil
}

// readServer reads the "server" block. An address nobody could have signed in
// at is damage, and the token beside it goes nowhere.
func (s *Session) readServer(b []byte) error {
	var raw struct {
		URL      string                     `json:"url"`
		Token    string                     `json:"token"`
		Features map[string]json.RawMessage `json:"features"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	if !hosts.IsUsableOrigin(raw.URL) {
		return errors.New("session file: it names an unusable server")
	}
	s.SessionToken = raw.Token
	s.Server = hosts.Server{URL: raw.URL, Features: map[string]bool{}}
	for name, v := range raw.Features {
		switch string(v) {
		case "true", "false":
			s.Server.Features[name] = string(v) == "true"
		default:
			if s.featuresExtra == nil {
				s.featuresExtra = map[string]json.RawMessage{}
			}
			s.featuresExtra[name] = v
		}
	}
	var err error
	s.serverExtra, err = extras(b, serverKeys)
	return err
}

// extras returns the object's members not in known.
func extras(b []byte, known []string) (map[string]json.RawMessage, error) {
	var all map[string]json.RawMessage
	if err := json.Unmarshal(b, &all); err != nil {
		return nil, err
	}
	for _, k := range known {
		delete(all, k)
	}
	if len(all) == 0 {
		return nil, nil
	}
	return all, nil
}

// encode writes the file body as serde_json::to_vec_pretty does: two-space
// indent, no HTML escaping, no trailing newline.
func (s *Session) encode() ([]byte, error) {
	compact, err := s.MarshalJSON()
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, compact, "", "  "); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// ── Store ────────────────────────────────────────────────────────────────────

// Store reads and writes atlas-session.json in one directory.
type Store struct{ Dir string }

// DefaultDir is the app-config directory for the desktop's identifier: macOS
// ~/Library/Application Support/dev.atlas.ide, Linux $XDG_CONFIG_HOME (only
// when absolute) or ~/.config, then dev.atlas.ide.
func DefaultDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", Identifier), nil
	case "windows":
		if d := os.Getenv("APPDATA"); d != "" {
			return filepath.Join(d, Identifier), nil
		}
		return "", errors.New("APPDATA is not set")
	default:
		if x := os.Getenv("XDG_CONFIG_HOME"); filepath.IsAbs(x) {
			return filepath.Join(x, Identifier), nil
		}
		return filepath.Join(home, ".config", Identifier), nil
	}
}

// DefaultStore is the store the desktop app reads.
func DefaultStore() (Store, error) {
	d, err := DefaultDir()
	return Store{Dir: d}, err
}

// Path is the session file's path.
func (st Store) Path() string { return filepath.Join(st.Dir, sessionFile) }

// Load reads the session. Any read or parse error means signed out.
func (st Store) Load() (*Session, bool) {
	b, err := os.ReadFile(st.Path())
	if err != nil {
		return nil, false
	}
	var s Session
	if err := json.Unmarshal(b, &s); err != nil || s.SessionToken == "" {
		return nil, false
	}
	return &s, true
}

// Save writes the session atomically: atlas-session.tmp opened 0600, renamed
// over the file, then chmod 0600 again.
func (st Store) Save(s *Session) error {
	body, err := s.encode()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(st.Dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", st.Dir, err)
	}
	tmp := filepath.Join(st.Dir, sessionTemp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) //nolint:gosec // G304: our own config directory
	if err != nil {
		return err
	}
	if err := f.Chmod(0o600); err != nil { // an existing temp file keeps its old mode
		_ = f.Close()
		return err
	}
	if _, err := f.Write(body); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, st.Path()); err != nil {
		return err
	}
	return os.Chmod(st.Path(), 0o600)
}

// Clear deletes the session file. A missing file is success.
func (st Store) Clear() error {
	if err := os.Remove(st.Path()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
