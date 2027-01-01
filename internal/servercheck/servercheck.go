// Package servercheck asks an address whether it is an Atlas server and
// whether a person may sign in there.
//
// GET {server}/api/instance, with no credential: a server that turns out to be
// somebody else's has been sent nothing. The table of answers is the client
// contract's (docs/client-contract.md in tryatlas/community, A3), shared with
// the desktop app down to the wording (ADR-0019).
package servercheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tryatlas/cli/internal/hosts"
)

const (
	timeout = 5 * time.Second
	maxBody = 1 << 20
	// protocol is the newest one this build speaks.
	protocol = 1
)

// Found is what a server says about itself.
type Found struct {
	URL        string // the address it says it is at, as it says it
	NeedsSetup bool
	Features   map[string]bool
}

// Why an address did not answer as an Atlas server.
var (
	errUnreachable = errors.New("unreachable")
	errOtherName   = errors.New("refuses this name for itself")
	errNotAtlas    = errors.New("not an Atlas server")
	errOutdated    = errors.New("does not say which product it is")
	errTooNew      = errors.New("speaks a newer protocol")
)

// secureError is a redirect to https on the same host.
type secureError struct{ url string }

func (e secureError) Error() string { return "is at " + e.url }

// Fetch asks origin what it is.
func Fetch(ctx context.Context, origin string) (Found, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// A redirect here is an answer, not a step.
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/api/instance", nil)
	if err != nil {
		return Found{}, errUnreachable
	}
	resp, err := c.Do(req)
	if err != nil {
		return Found{}, errUnreachable
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		if to := secureTwin(origin, resp.Header.Get("Location")); to != "" {
			return Found{}, secureError{to}
		}
		return Found{}, errNotAtlas
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return Found{}, errUnreachable
	}
	return read(resp.StatusCode, body)
}

// secureTwin is to's origin when it is this same host over https, else "".
func secureTwin(origin, to string) string {
	from, err := url.Parse(origin)
	if err != nil || to == "" {
		return ""
	}
	u, err := from.Parse(to)
	if err != nil || from.Scheme != "http" || u.Scheme != "https" || !strings.EqualFold(from.Hostname(), u.Hostname()) {
		return ""
	}
	o, err := hosts.ParseAddress("https://" + u.Host)
	if err != nil {
		return ""
	}
	return o
}

func read(status int, body []byte) (Found, error) {
	if !json.Valid(body) {
		if status == http.StatusBadRequest {
			return Found{}, errOtherName
		}
		return Found{}, errNotAtlas
	}
	var keys map[string]json.RawMessage
	if json.Unmarshal(body, &keys) != nil || keys == nil {
		return Found{}, errNotAtlas
	}
	ok := status >= 200 && status < 300
	if _, named := keys["product"]; ok && !named {
		return Found{}, errOutdated
	}
	var a struct {
		Product    string                     `json:"product"`
		Protocol   uint64                     `json:"protocol"`
		URL        string                     `json:"url"`
		NeedsSetup bool                       `json:"needsSetup"`
		Features   map[string]json.RawMessage `json:"features"`
	}
	if json.Unmarshal(body, &a) != nil || !ok || a.Product != "atlas" {
		return Found{}, errNotAtlas
	}
	if a.Protocol > protocol {
		return Found{}, errTooNew
	}
	f := Found{URL: a.URL, NeedsSetup: a.NeedsSetup, Features: map[string]bool{}}
	for name, v := range a.Features { // names and values of a newer server are no complaint
		var on *bool
		if json.Unmarshal(v, &on) == nil && on != nil {
			f.Features[name] = *on
		}
	}
	return f, nil
}

// Kind is what to do next with a typed address.
type Kind int

// Kinds of answer.
const (
	// Ready: sign in at Server.
	Ready Kind = iota
	// Unencrypted: sign in at Server once the person has read that the
	// connection to it is not encrypted and chosen to go on.
	Unencrypted
	// NeedsSetup: no account on it yet, so nobody could approve a sign-in.
	NeedsSetup
	// Elsewhere: not here, but the person may choose to try Server.URL.
	Elsewhere
	// Refused: say why.
	Refused
)

// Answer is a typed address judged.
type Answer struct {
	Kind    Kind
	Server  hosts.Server
	Message string
}

func refused(format string, args ...any) Answer {
	return Answer{Kind: Refused, Message: fmt.Sprintf(format, args...)}
}

// Probe takes a typed address all the way to an answer.
func Probe(ctx context.Context, typed string) Answer {
	origin, err := hosts.ParseAddress(typed)
	if err != nil {
		return refused("%s", err)
	}
	found, err := Fetch(ctx, origin)
	if errors.Is(err, errUnreachable) {
		if plain := plainTwin(typed, origin); plain != "" {
			if f, perr := Fetch(ctx, plain); !errors.Is(perr, errUnreachable) {
				return judge(plain, f, perr)
			}
		}
	}
	return judge(origin, found, err)
}

// plainTwin is origin over http, to try when nothing answers over https: only
// for a private address typed with no scheme. A typed https:// is never
// lowered.
func plainTwin(typed, origin string) string {
	if strings.Contains(typed, "://") || !hosts.IsPrivate(origin) {
		return ""
	}
	o, err := hosts.ParseAddress("http://" + strings.TrimSpace(typed))
	if err != nil {
		return ""
	}
	return o
}

func judge(origin string, found Found, err error) Answer {
	var secure secureError
	switch {
	case err == nil:
	case errors.As(err, &secure):
		return Answer{Kind: Elsewhere, Server: hosts.Server{URL: secure.url}, Message: "this server is at " + secure.url}
	case errors.Is(err, errOtherName):
		return refused("%s is an Atlas server set up under another address; use the one in its APP_URL", origin)
	case errors.Is(err, errOutdated):
		return refused("there is no Atlas server at %s, or it needs an update", origin)
	case errors.Is(err, errTooNew):
		return refused("this server needs a newer version of atlas-cli on this computer (atlas-cli update)")
	case errors.Is(err, errNotAtlas):
		return refused("there is no Atlas server at %s", origin)
	default:
		return refused("nothing answers at %s; is Atlas running?", origin)
	}

	// Before what it calls itself: a server nobody has set up may not know its
	// address yet, and this is the one the person can reach it at.
	if found.NeedsSetup {
		return Answer{Kind: NeedsSetup, Server: hosts.Server{URL: origin},
			Message: "this server has no account yet; open " + origin + "/setup in a browser to make the first one"}
	}
	if found.URL == "" {
		return refused("this server does not say what its address is; set APP_URL on it to %s", origin)
	}
	// Read as if it had been typed, so that a path or a capital letter in it
	// does not make one server look like two.
	named, perr := hosts.ParseAddress(found.URL)
	switch {
	case perr != nil:
		return refused("this server calls itself %s: %s", found.URL, perr)
	case named == origin:
	case hosts.IsLoopback(named) && hosts.IsLoopback(origin) && hosts.Port(named) == hosts.Port(origin):
		// localhost and 127.0.0.1 are one server when the port agrees, and its
		// own name for itself is the one its links and tokens carry.
	case hosts.IsLoopback(named) && !hosts.IsLoopback(origin):
		// Its address means "this computer" to whoever reads it, and this is
		// not the computer it runs on.
		return refused("this server is set up for its own computer only; set APP_URL on it to %s", origin)
	default:
		return Answer{Kind: Elsewhere, Server: hosts.Server{URL: named}, Message: "this server calls itself " + named}
	}

	srv := hosts.Server{URL: named, Features: found.Features}
	if hosts.IsUnencrypted(named) {
		return Answer{Kind: Unencrypted, Server: srv,
			Message: "the connection to " + srv.Label() + " is not encrypted. Anyone on the same network could read your sign-in and your work. Go on only if you trust this network."}
	}
	return Answer{Kind: Ready, Server: srv}
}
