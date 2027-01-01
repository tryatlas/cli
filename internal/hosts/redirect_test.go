package hosts

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestARedirectToAnotherOriginIsNotFollowed(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	home := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/away":
			http.Redirect(w, r, other.URL+"/ingest", http.StatusTemporaryRedirect)
		case "/near":
			http.Redirect(w, r, "/here", http.StatusTemporaryRedirect)
		default:
			_, _ = io.WriteString(w, "here")
		}
	}))
	defer home.Close()
	c := &http.Client{CheckRedirect: SameOrigin}

	req, _ := http.NewRequest(http.MethodPost, home.URL+"/away", strings.NewReader("rows"))
	req.Header.Set("Authorization", "Bearer secret")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTemporaryRedirect || elsewhere.Load() != 0 {
		t.Fatalf("status %d, the other origin was asked %d time(s)", resp.StatusCode, elsewhere.Load())
	}

	resp, err = c.Get(home.URL + "/near")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(b) != "here" {
		t.Fatalf("a redirect within the origin was not followed: %d %q", resp.StatusCode, b)
	}
}
