// Command backupstore is a small server that keeps Arcology tenant backups as files in one directory (on lab-host
// in the lab: /srv/lab-storage/arcology-backups). It speaks PUT and GET on /backups/<id> with a bearer
// token, writes atomically, and refuses ids that are not plain names. Standard library only.
//
//	backupstore -dir /backups -token-file /run/secrets/token -listen :8080
package main

import (
	"crypto/subtle"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var validID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,200}$`)

const maxBody = 1 << 30 // a tenant backup is a few megabytes; a gigabyte is a bug

func newHandler(dir, token string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	mux.HandleFunc("/backups/", func(w http.ResponseWriter, r *http.Request) {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if token == "" || subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/backups/")
		if !validID.MatchString(id) || strings.Contains(id, "..") {
			http.Error(w, "invalid backup id", http.StatusBadRequest)
			return
		}
		path := filepath.Join(dir, id+".json")
		switch r.Method {
		case http.MethodPut:
			tmp, err := os.CreateTemp(dir, ".upload-*")
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			defer func() { _ = os.Remove(tmp.Name()) }()
			n, err := io.Copy(tmp, http.MaxBytesReader(w, r.Body, maxBody))
			if err == nil {
				err = tmp.Sync()
			}
			if cerr := tmp.Close(); err == nil {
				err = cerr
			}
			if err == nil && n == 0 {
				err = fmt.Errorf("empty body")
			}
			if err == nil {
				err = os.Rename(tmp.Name(), path)
			}
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			log.Printf("stored %s (%d bytes)", id, n)
			w.WriteHeader(http.StatusCreated)
		case http.MethodGet:
			f, err := os.Open(path)
			if os.IsNotExist(err) {
				http.NotFound(w, r)
				return
			}
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			defer func() { _ = f.Close() }()
			_, _ = io.Copy(w, f)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})
	return mux
}

func main() {
	dir := flag.String("dir", "/backups", "directory that holds the backups")
	tokenFile := flag.String("token-file", "", "file holding the bearer token")
	listen := flag.String("listen", ":8080", "listen address")
	flag.Parse()
	tok, err := os.ReadFile(*tokenFile)
	if err != nil || len(strings.TrimSpace(string(tok))) < 16 {
		log.Fatalf("a token of at least 16 characters is required in %q: %v", *tokenFile, err)
	}
	if err := os.MkdirAll(*dir, 0o750); err != nil {
		log.Fatal(err)
	}
	log.Printf("backupstore on %s, directory %s", *listen, *dir)
	log.Fatal(http.ListenAndServe(*listen, newHandler(*dir, strings.TrimSpace(string(tok)))))
}
