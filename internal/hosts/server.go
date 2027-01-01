package hosts

import "strings"

// The features of a self-hosted server the CLI acts on.
const (
	FeatureSync   = "sync"
	FeatureGroups = "groups"
)

// Server is Atlas Cloud (the zero value), or a server somebody runs
// themselves: a "Local server" to the person choosing it, never "local" in
// code, which names what stays on this machine (ADR-0019).
type Server struct {
	// URL is an origin as ParseAddress returns it; "" is Atlas Cloud. It is
	// what a stored record names a server by.
	URL string
	// Features is the server's own answer, as last heard.
	Features map[string]bool
}

// Cloud is the hosted service at tryatlas.cc.
var Cloud = Server{}

// SelfHosted reports a server that is not Atlas Cloud.
func (s Server) SelfHosted() bool { return s.URL != "" }

// Same reports one server, whatever features each value last heard of.
func (s Server) Same(o Server) bool { return s.URL == o.URL }

// Has reports a feature. Atlas Cloud has everything (each organisation's own
// flags decide the rest); a self-hosted server has what it says, and a name it
// does not mention is off.
func (s Server) Has(feature string) bool { return !s.SelfHosted() || s.Features[feature] }

// Label is how a person knows the server.
func (s Server) Label() string { return Label(s.URL) }

// Label is how a person knows the server at url: host, and port when it has
// one. "" is Atlas Cloud.
func Label(url string) string {
	if url == "" {
		return "Atlas Cloud"
	}
	_, rest, ok := strings.Cut(url, "://")
	if !ok {
		return url
	}
	return rest
}

// Auth is the server's auth host including its /api/auth prefix. The
// overrides (ATLAS_AUTH_URL and the others) are Atlas Cloud's: a session that
// names its server means that server.
func (s Server) Auth() string {
	if s.SelfHosted() {
		return s.URL + "/api/auth"
	}
	return Auth()
}

// Ingest is the server's capture sync and workspaces host.
func (s Server) Ingest() string {
	if s.SelfHosted() {
		return s.URL + "/ingest"
	}
	return Ingest()
}
