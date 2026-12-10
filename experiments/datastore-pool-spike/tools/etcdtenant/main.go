// etcdtenant dumps and restores ONE tenant's key range in the shared etcd pool, using etcd's native gRPC
// client with certificate-CN authentication (etcd's JSON gateway ignores the CN, so it cannot be used).
//
//	etcdtenant dump    <tenant> <file>   consistent dump of /tenant-<tenant>/ (every page at one revision)
//	etcdtenant restore <tenant> <file>   replace /tenant-<tenant>/ with the dump (stop the tenant apiserver first)
//
// It authenticates as the admin certificate mounted at /certs (CN root).
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
)

type kv struct {
	K string `json:"k"`
	V string `json:"v"`
}

type dump struct {
	Tenant   string `json:"tenant"`
	Revision int64  `json:"revision"`
	Keys     []kv   `json:"keys"`
}

func client() *clientv3.Client {
	ca, err := os.ReadFile("/certs/ca.crt")
	must(err)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca)
	cert, err := tls.LoadX509KeyPair("/certs/root.crt", "/certs/root.key")
	must(err)
	cli, err := clientv3.New(clientv3.Config{
		Endpoints: []string{
			"https://etcd-0.etcd-pool.spike-dspool.svc:2379",
			"https://etcd-1.etcd-pool.spike-dspool.svc:2379",
			"https://etcd-2.etcd-pool.spike-dspool.svc:2379",
		},
		DialTimeout: 10 * time.Second,
		TLS:         &tls.Config{RootCAs: pool, Certificates: []tls.Certificate{cert}},
	})
	must(err)
	return cli
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func main() {
	if len(os.Args) != 4 {
		fmt.Fprintln(os.Stderr, "usage: etcdtenant dump|restore <tenant> <file>")
		os.Exit(2)
	}
	mode, tenant, file := os.Args[1], os.Args[2], os.Args[3]
	prefix := fmt.Sprintf("/tenant-%s/", tenant)
	cli := client()
	defer cli.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	start := time.Now()

	switch mode {
	case "dump":
		var out dump
		out.Tenant = tenant
		cursor := prefix
		rangeEnd := clientv3.GetPrefixRangeEnd(prefix)
		for {
			opts := []clientv3.OpOption{clientv3.WithRange(rangeEnd), clientv3.WithLimit(500)}
			if out.Revision != 0 {
				opts = append(opts, clientv3.WithRev(out.Revision)) // same revision for every page: a consistent snapshot
			}
			resp, err := cli.Get(ctx, cursor, opts...)
			must(err)
			if out.Revision == 0 {
				out.Revision = resp.Header.Revision
			}
			for _, e := range resp.Kvs {
				out.Keys = append(out.Keys, kv{base64.StdEncoding.EncodeToString(e.Key), base64.StdEncoding.EncodeToString(e.Value)})
			}
			if !resp.More || len(resp.Kvs) == 0 {
				break
			}
			cursor = string(resp.Kvs[len(resp.Kvs)-1].Key) + "\x00"
		}
		b, err := json.Marshal(out)
		must(err)
		must(os.WriteFile(file, b, 0o600))
		fmt.Printf("dumped %d keys (%.1f KB) of tenant %s at revision %d in %.2f s\n", len(out.Keys), float64(len(b))/1024*0.75, tenant, out.Revision, time.Since(start).Seconds())

	case "restore":
		raw, err := os.ReadFile(file)
		must(err)
		var in dump
		must(json.Unmarshal(raw, &in))
		if in.Tenant != tenant {
			must(fmt.Errorf("dump belongs to tenant %s, not %s", in.Tenant, tenant))
		}
		del, err := cli.Delete(ctx, prefix, clientv3.WithPrefix())
		must(err)
		for i := 0; i < len(in.Keys); i += 100 { // the pool allows 128 operations per transaction
			end := i + 100
			if end > len(in.Keys) {
				end = len(in.Keys)
			}
			var ops []clientv3.Op
			for _, e := range in.Keys[i:end] {
				k, _ := base64.StdEncoding.DecodeString(e.K)
				v, _ := base64.StdEncoding.DecodeString(e.V)
				ops = append(ops, clientv3.OpPut(string(k), string(v)))
			}
			_, err := cli.Txn(ctx).Then(ops...).Commit()
			must(err)
		}
		fmt.Printf("replaced tenant %s range: deleted %d keys, restored %d keys in %.2f s\n", tenant, del.Deleted, len(in.Keys), time.Since(start).Seconds())

	default:
		must(fmt.Errorf("unknown mode %q", mode))
	}
}
