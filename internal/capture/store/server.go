package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/tryatlas/cli/internal/hosts"
)

// Which server a Project syncs to, and whether it may be sent to now
// (ADR-0019; the client contract's A6, shared with the desktop's
// crates/atlas-checkpoint/src/server.rs).
//
// A server can claim any organisation id it likes, so membership alone does
// not prove where a Project belongs. Each Project records its server beside
// sessions.db. A file rather than a column, because the desktop reads the same
// database and each program refuses a schema it does not know.

// ProjectServer is .atlas/server.json.
type ProjectServer struct {
	URL         *string `json:"url"` // null for Atlas Cloud
	WorkspaceID string  `json:"workspaceId"`
}

func (p *ProjectServer) home() string {
	if p == nil || p.URL == nil {
		return ""
	}
	return *p.URL
}

func serverPath(root string) string { return filepath.Join(root, DirName, "server.json") }

// RecordedServer reads root's record; nil is no file, which means Atlas Cloud:
// every Project bound before self-hosting existed. A file that cannot be read
// is an error and not nil: taking it for Atlas Cloud would send a self-hosted
// Project there.
func RecordedServer(root string) (*ProjectServer, error) {
	b, err := os.ReadFile(serverPath(root))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read server.json: %w", err)
	}
	var p *ProjectServer
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("read server.json: %w", err)
	}
	if p == nil || p.WorkspaceID == "" || (p.URL != nil && *p.URL == "") {
		return nil, errors.New("read server.json: it does not say which Project on which server")
	}
	return p, nil
}

// HomeOf is the address of the server root syncs to, "" for Atlas Cloud.
func HomeOf(root string) (string, error) {
	p, err := RecordedServer(root)
	return p.home(), err
}

// SameHome reports two Projects on one server; an unreadable record is no
// answer, so not the same.
func SameHome(a, b string) bool {
	ha, erra := HomeOf(a)
	hb, errb := HomeOf(b)
	return erra == nil && errb == nil && ha == hb
}

func recordServer(root string, p ProjectServer) error {
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(serverPath(root)), "server-*.tmp")
	if err != nil {
		return fmt.Errorf("write server.json: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // gone already once renamed
	_, err = tmp.Write(b)
	if cerr := errors.Join(tmp.Chmod(0o644), tmp.Sync(), tmp.Close()); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), serverPath(root))
	}
	if err != nil {
		return fmt.Errorf("write server.json: %w", err)
	}
	return nil
}

// previousServer is where root's rows were last headed, nil when nowhere: its
// record, or for a Project bound before there were records, Atlas Cloud. An
// unreadable record is not "nowhere": it counts as somewhere else, so the new
// destination is sent everything rather than missing something.
func previousServer(root string, b *Binding) *ProjectServer {
	p, err := RecordedServer(root)
	switch {
	case err != nil:
		return &ProjectServer{}
	case p != nil:
		return p
	case b != nil && b.RemoteWorkspaceID != nil:
		return &ProjectServer{WorkspaceID: *b.RemoteWorkspaceID}
	}
	return nil
}

// Sender is the signed-in account, as far as sending is concerned.
type Sender struct {
	Server hosts.Server
	// Orgs are the organisations the account is in; nil when not known yet,
	// which means wait rather than yes.
	Orgs []string
}

// Parked is why a Project may not be sent right now: nothing goes out and no
// row changes state until the right account is signed in.
type Parked struct {
	Reason string
	// Stale is a reason that asking the server for the account's
	// organisations again could settle.
	Stale bool
}

func (p *Parked) Error() string { return p.Reason }

// MaySend reports whether the Project at root, bound as b to the cloud, may be
// sent by this account: nil when it may. It is asked before anything goes out:
// a row that is sent first and refused after has already been read by the
// wrong server.
func MaySend(root string, b *Binding, by Sender) *Parked {
	rec, err := RecordedServer(root)
	if err != nil {
		return &Parked{Reason: "its record of where it syncs cannot be read; atlas-cli init binds it again"}
	}
	home := rec.home()
	switch {
	case home != by.Server.URL:
		return &Parked{Reason: fmt.Sprintf("syncs to %s, and you are signed in to %s", hosts.Label(home), by.Server.Label())}
	case home != "" && (b.RemoteWorkspaceID == nil || *b.RemoteWorkspaceID != rec.WorkspaceID):
		return &Parked{Reason: "its binding and its record of where it syncs disagree; atlas-cli init binds it again"}
	case !by.Server.Has(hosts.FeatureSync):
		return &Parked{Reason: by.Server.Label() + " does not sync Projects"}
	case by.Orgs == nil:
		return &Parked{Reason: "your organisations are not known yet (atlas-cli whoami --refresh)", Stale: true}
	case b.OrgID == nil || !slices.Contains(by.Orgs, *b.OrgID):
		return &Parked{Reason: "it belongs to an organisation you are not in (atlas-cli org list)", Stale: true}
	}
	return nil
}
