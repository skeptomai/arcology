package datastore

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestHTTPBackupStoreRoundTrip(t *testing.T) {
	var mu sync.Mutex
	files := map[string][]byte{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			files[r.URL.Path] = b
			w.WriteHeader(201)
		case http.MethodGet:
			b, ok := files[r.URL.Path]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(b)
		}
	}))
	defer srv.Close()
	s := &HTTPBackupStore{BaseURL: srv.URL, Token: "tok"}
	in := Backup{Prefix: "/t/a/", Revision: 7, KVs: []KV{{Key: []byte("/t/a/k"), Value: []byte{0, 1, 2, 255}}}}
	if err := s.Put(context.Background(), "id-1", in); err != nil {
		t.Fatal(err)
	}
	out, err := s.Get(context.Background(), "id-1")
	if err != nil {
		t.Fatal(err)
	}
	if out.Prefix != in.Prefix || out.Revision != 7 || len(out.KVs) != 1 || string(out.KVs[0].Key) != "/t/a/k" || string(out.KVs[0].Value) != string([]byte{0, 1, 2, 255}) {
		t.Fatalf("round trip changed the backup: %+v", out)
	}
	if _, err := s.Get(context.Background(), "missing"); err == nil {
		t.Fatal("expected not found")
	}
	bad := &HTTPBackupStore{BaseURL: srv.URL, Token: "wrong"}
	if err := bad.Put(context.Background(), "x", in); err == nil {
		t.Fatal("expected an auth error")
	}
}
