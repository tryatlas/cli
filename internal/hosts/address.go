package hosts

import (
	"errors"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// Why a typed address cannot be used, in the desktop's words.
var (
	ErrAddressEmpty       = errors.New("type the server's address")
	ErrAddressInvalid     = errors.New("that is not a server address; try something like http://localhost:8000")
	ErrAddressCredentials = errors.New("leave the user name and password out of the address")
	ErrAddressPlaintext   = errors.New("use https for a server on the internet: your sign-in would travel in the open")
)

// ParseAddress turns what a person typed into an origin: scheme, host and
// port, no slash.
//
// With no scheme, a loopback host is http and any other is https. Path, query
// and fragment are dropped. Plain http is accepted for a loopback host and for
// an address on a private network, never for any other: everything the CLI
// sends rides on this address, the credential included. Whoever signs a person
// in over an IsUnencrypted origin has to tell them first.
func ParseAddress(typed string) (string, error) {
	typed = strings.TrimSpace(typed)
	if typed == "" {
		return "", ErrAddressEmpty
	}
	schemeless := !strings.Contains(typed, "://")
	if schemeless {
		typed = "https://" + typed
	}
	u, err := url.Parse(typed)
	if err != nil {
		return "", ErrAddressInvalid
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", ErrAddressInvalid
	}
	if u.User != nil {
		return "", ErrAddressCredentials
	}
	host, ok := hostOf(u)
	if !ok {
		return "", ErrAddressInvalid
	}
	if schemeless && isLoopback(host) {
		scheme = "http"
	}
	if scheme == "http" && !isLoopback(host) && !isPrivate(host) {
		return "", ErrAddressPlaintext
	}
	origin := scheme + "://" + host
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil {
			return "", ErrAddressInvalid
		}
		if (scheme != "http" || n != 80) && (scheme != "https" || n != 443) {
			origin += ":" + strconv.FormatUint(n, 10)
		}
	}
	return origin, nil
}

// hostOf is u's host as an origin spells it: lower case, an IPv6 address in
// its short form and in brackets. A name outside ASCII is refused rather than
// guessed at.
func hostOf(u *url.URL) (string, bool) {
	h := strings.ToLower(u.Hostname())
	if h == "" {
		return "", false
	}
	if strings.Contains(h, ":") {
		ip, err := netip.ParseAddr(h)
		if err != nil || ip.Zone() != "" {
			return "", false
		}
		return "[" + ip.String() + "]", true
	}
	for _, c := range h {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '.' && c != '_' {
			return "", false
		}
	}
	return h, true
}

// IsUsableOrigin reports an origin a person could have signed in at, exactly
// as ParseAddress returns one. What is read back from a file is held to it.
func IsUsableOrigin(s string) bool {
	o, err := ParseAddress(s)
	return err == nil && o == s
}

// IsLoopback reports an origin that means "the computer reading it".
func IsLoopback(origin string) bool { return isLoopback(originHost(origin)) }

// IsPrivate reports an address on a private network. By number only: a name
// says nothing about where it leads.
func IsPrivate(origin string) bool { return isPrivate(originHost(origin)) }

// IsUnencrypted reports whether what is sent to origin crosses a network in
// the open.
func IsUnencrypted(origin string) bool {
	return strings.HasPrefix(origin, "http://") && !IsLoopback(origin)
}

// Port is the port origin is reached on.
func Port(origin string) string {
	u, err := url.Parse(origin)
	switch {
	case err != nil:
		return ""
	case u.Port() != "":
		return u.Port()
	case u.Scheme == "http":
		return "80"
	}
	return "443"
}

func originHost(origin string) string {
	u, err := url.Parse(origin)
	if err != nil {
		return ""
	}
	h, _ := hostOf(u)
	return h
}

func ipOf(host string) (netip.Addr, bool) {
	ip, err := netip.ParseAddr(strings.Trim(host, "[]"))
	return ip, err == nil && !ip.Is4In6()
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip, ok := ipOf(host)
	return ok && ip.IsLoopback()
}

// isPrivate: 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16 and fc00::/7, the
// ranges a self-hosted server itself answers to by number.
func isPrivate(host string) bool {
	ip, ok := ipOf(host)
	return ok && ip.IsPrivate()
}
