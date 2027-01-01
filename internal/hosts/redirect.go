package hosts

import (
	"errors"
	"net/http"
)

// SameOrigin is the redirect rule of every client that carries a credential
// or captured rows: a redirect is followed within the origin it was sent to
// and nowhere else. Go's own rule drops the Authorization header only when
// the host changes, so a redirect from https to http on the same host would
// repeat the token in the clear, and a 307 to another host would repeat the
// body there. The redirect itself is handed back as the answer.
func SameOrigin(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if from := via[0].URL; req.URL.Scheme != from.Scheme || req.URL.Host != from.Host {
		return http.ErrUseLastResponse
	}
	return nil
}
