package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	pathA = "/backups/a-r1-2"
	put   = "PUT"
	get   = "GET"
)

func do(t *testing.T, srv *httptest.Server, method, path, token, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestPutGetAndRefusals(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(newHandler(dir, "0123456789abcdef"))
	defer srv.Close()
	tok := "0123456789abcdef"
	if c, _ := do(t, srv, put, pathA, tok, `{"x":1}`); c != 201 {
		t.Fatalf("put: %d", c)
	}
	if c, b := do(t, srv, get, pathA, tok, ""); c != 200 || b != `{"x":1}` {
		t.Fatalf("get: %d %q", c, b)
	}
	for name, tc := range map[string]struct {
		method, path, token, body string
		want                      int
	}{
		"no token":    {get, pathA, "", "", 401},
		"wrong token": {get, pathA, "nope", "", 401},
		"missing":     {get, "/backups/none", tok, "", 404},
		"path escape": {put, "/backups/..%2Fevil", tok, "x", 400},
		"dots":        {put, "/backups/a..b", tok, "x", 400},
		"empty body":  {put, "/backups/empty", tok, "", 500},
		"bad method":  {"DELETE", pathA, tok, "", 405},
		"slash in id": {put, "/backups/a/b", tok, "x", 400},
	} {
		if c, _ := do(t, srv, tc.method, tc.path, tc.token, tc.body); c != tc.want {
			t.Errorf("%s: got %d want %d", name, c, tc.want)
		}
	}
}

func TestNoTokenConfiguredRefusesEverything(t *testing.T) {
	srv := httptest.NewServer(newHandler(t.TempDir(), ""))
	defer srv.Close()
	if c, _ := do(t, srv, get, "/backups/x", "", ""); c != 401 {
		t.Fatalf("got %d", c)
	}
}
