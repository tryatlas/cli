package hosts

import (
	"errors"
	"testing"
)

// Oracle: the desktop's crates/atlas-endpoints/src/address.rs and the client
// contract's A2, with plain http allowed on a private network.
func TestParseAddress(t *testing.T) {
	for typed, want := range map[string]string{
		"localhost:8000":    "http://localhost:8000",
		"127.0.0.1:8000":    "http://127.0.0.1:8000",
		"[::1]:8000":        "http://[::1]:8000",
		"atlas.example.com": "https://atlas.example.com",
		"192.168.0.10:8000": "https://192.168.0.10:8000",
		"  HTTPS://Atlas.Example.com:8443/timeline?org=1#x  ": "https://atlas.example.com:8443",
		"http://localhost:8000/":                              "http://localhost:8000",
		"https://atlas.example.com:443":                       "https://atlas.example.com",
		"http://192.168.0.20:80":                              "http://192.168.0.20",
		"http://127.1.2.3:9":                                  "http://127.1.2.3:9",
		"http://10.0.0.1":                                     "http://10.0.0.1",
		"http://172.16.0.1:8000":                              "http://172.16.0.1:8000",
		"http://[FD00:0:0::1]:8000":                           "http://[fd00::1]:8000",
	} {
		if got, err := ParseAddress(typed); err != nil || got != want {
			t.Errorf("ParseAddress(%q) = %q, %v; want %q", typed, got, err, want)
		}
	}
	for typed, want := range map[string]error{
		"   ":                                   ErrAddressEmpty,
		"ftp://localhost":                       ErrAddressInvalid,
		"file:///etc/passwd":                    ErrAddressInvalid,
		"not an address":                        ErrAddressInvalid,
		"http://localhost:99999":                ErrAddressInvalid,
		"https://me:secret@atlas.example.com":   ErrAddressCredentials,
		"http://localhost@evil.example":         ErrAddressCredentials,
		"http://atlas.example.com":              ErrAddressPlaintext,
		"http://localhost.example.com":          ErrAddressPlaintext,
		"http://192.168.0.20.example.com":       ErrAddressPlaintext,
		"http://8.8.8.8:8000":                   ErrAddressPlaintext,
		"http://172.32.0.1":                     ErrAddressPlaintext,
		"http://[2001:db8::1]:8000":             ErrAddressPlaintext,
		"http://[::ffff:192.168.0.1]:8000/path": ErrAddressPlaintext,
	} {
		if got, err := ParseAddress(typed); !errors.Is(err, want) {
			t.Errorf("ParseAddress(%q) = %q, %v; want %v", typed, got, err, want)
		}
	}
}

func TestOriginKinds(t *testing.T) {
	if !IsUnencrypted("http://192.168.0.20:8000") || IsUnencrypted("https://192.168.0.20:8000") || IsUnencrypted("http://localhost:8000") {
		t.Error("only http to another computer is unencrypted")
	}
	if !IsUsableOrigin("http://localhost:8000") || IsUsableOrigin("http://localhost:8000/") || IsUsableOrigin("http://atlas.example.com") || IsUsableOrigin("") {
		t.Error("a usable origin is one parsing leaves alone")
	}
}

func TestASelfHostedServerIgnoresTheOverrides(t *testing.T) {
	t.Setenv("ATLAS_AUTH_URL", "http://127.0.0.1:8099/auth")
	t.Setenv("ATLAS_INGEST_URL", "http://127.0.0.1:8099/ingest")
	s := Server{URL: "http://localhost:8000", Features: map[string]bool{"sync": true, "chat": false}}
	if s.Auth() != "http://localhost:8000/api/auth" || s.Ingest() != "http://localhost:8000/ingest" {
		t.Errorf("%s %s", s.Auth(), s.Ingest())
	}
	if Cloud.Auth() != "http://127.0.0.1:8099/auth" || Cloud.Ingest() != "http://127.0.0.1:8099/ingest" {
		t.Errorf("%s %s", Cloud.Auth(), Cloud.Ingest())
	}
	if !s.Has("sync") || s.Has("chat") || s.Has("groups") || !Cloud.Has("groups") {
		t.Error("a feature a server does not mention is off; Atlas Cloud has all")
	}
	if s.Label() != "localhost:8000" || Cloud.Label() != "Atlas Cloud" {
		t.Errorf("%q %q", s.Label(), Cloud.Label())
	}
}
