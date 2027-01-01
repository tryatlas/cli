package servercheck

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const body = `{"product":"atlas","edition":"community","protocol":1,"url":"http://localhost:8000",
"needsSetup":false,"registration":"invite","features":{"sync":true,"chat":false,"new":{"a":1},"odd":null}}`

func says(origin string, status int, b string) Answer {
	f, err := read(status, []byte(b))
	return judge(origin, f, err)
}

// Oracle: the client contract's A3, row by row.
func TestTheContractsTable(t *testing.T) {
	const here = "http://localhost:8000"
	with := func(old, now string) string { return strings.Replace(body, old, now, 1) }
	for _, c := range []struct {
		name, origin string
		status       int
		body         string
		kind         Kind
		url, says    string
	}{
		{"ready", here, 200, body, Ready, here, ""},
		{"the other loopback name", "http://127.0.0.1:8000", 200, body, Ready, here, ""},
		{"another loopback port", "http://localhost:9000", 200, body, Elsewhere, here, "calls itself"},
		{"400 and not JSON", here, 400, "nope", Refused, "", "APP_URL"},
		{"400 in JSON", here, 400, `{"product":"atlas"}`, Refused, "", "no Atlas server"},
		{"a web page", here, 200, "<!doctype html>", Refused, "", "no Atlas server at"},
		{"another product", here, 200, `{"product":"other"}`, Refused, "", "no Atlas server at"},
		{"a list", here, 200, `[]`, Refused, "", "no Atlas server at"},
		{"null", here, 200, `null`, Refused, "", "no Atlas server at"},
		{"before product", here, 200, `{"needsSetup":false}`, Refused, "", "needs an update"},
		{"too new", here, 200, with(`"protocol":1`, `"protocol":2`), Refused, "", "newer version"},
		{"no account yet", "http://192.168.0.5:8000", 200, with(`"needsSetup":false`, `"needsSetup":true`), NeedsSetup, "http://192.168.0.5:8000", "http://192.168.0.5:8000/setup"},
		{"its own computer only", "http://192.168.0.5:8000", 200, body, Refused, "", "its own computer only"},
		{"no address of its own", here, 200, with("http://localhost:8000", ""), Refused, "", "set APP_URL"},
		{"calls itself another", here, 200, with("http://localhost:8000", "https://Atlas.example.com/"), Elsewhere, "https://atlas.example.com", "calls itself"},
		{"calls itself what is unusable", here, 200, with("http://localhost:8000", "http://atlas.example.com"), Refused, "", "use https"},
		{"plain http on a network", "http://192.168.0.5:8000", 200, with("http://localhost:8000", "http://192.168.0.5:8000"), Unencrypted, "http://192.168.0.5:8000", "not encrypted"},
	} {
		got := says(c.origin, c.status, c.body)
		if got.Kind != c.kind || got.Server.URL != c.url || !strings.Contains(got.Message, c.says) {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
	f := says(here, 200, body).Server.Features
	if !f["sync"] || f["chat"] || len(f) != 2 {
		t.Errorf("features: %v", f)
	}
}

func TestProbeSendsNoCredentialAndFollowsNoRedirect(t *testing.T) {
	hits := 0
	var to string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path != "/api/instance" || r.Header.Get("Authorization") != "" {
			t.Errorf("%s %v", r.URL, r.Header)
		}
		http.Redirect(w, r, to, http.StatusMovedPermanently)
	}))
	defer srv.Close()
	to = strings.Replace(srv.URL, "http://", "https://", 1) + "/api/instance"
	got := Probe(context.Background(), srv.URL)
	if got.Kind != Elsewhere || got.Server.URL != strings.TrimSuffix(to, "/api/instance") {
		t.Errorf("%+v", got)
	}
	to = "https://evil.example/api/instance"
	if got := Probe(context.Background(), srv.URL); got.Kind != Refused {
		t.Errorf("another host: %+v", got)
	}
	if hits != 2 {
		t.Errorf("%d requests", hits)
	}
	srv.Close()
	if got := Probe(context.Background(), srv.URL); got.Kind != Refused || !strings.Contains(got.Message, "nothing answers") {
		t.Errorf("closed: %+v", got)
	}
}

func TestHTTPIsTriedOnlyForAPrivateAddressWithNoScheme(t *testing.T) {
	for _, c := range [][3]string{
		{"192.168.0.20:8000", "https://192.168.0.20:8000", "http://192.168.0.20:8000"},
		{"https://192.168.0.20:8000", "https://192.168.0.20:8000", ""},
		{"atlas.example.com", "https://atlas.example.com", ""},
	} {
		if got := plainTwin(c[0], c[1]); got != c[2] {
			t.Errorf("plainTwin(%q) = %q", c[0], got)
		}
	}
}
