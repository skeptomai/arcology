// loadgen puts a Kubernetes-API-shaped workload on one or more tenant apiservers and reports latency
// percentiles per operation. It is the shared load generator of the datastore pool spike: the same
// workload runs against an etcd pool and a Postgres-under-kine pool, so the numbers are comparable.
//
// Per tenant it drives a paced mix of create, get, update, list and delete on ConfigMaps in the
// namespace "load", plus one watch that measures create-to-event lag. A tenant can be made "noisy"
// (unthrottled, large objects) to test the effect of one tenant on the others.
//
// Run with: go run main.go -tenants 1-5 -duration 60s -rate 50
// Output: progress on stderr, one JSON document on stdout.
package main

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type stats struct {
	mu    sync.Mutex
	lat   []time.Duration
	errs  int
	codes map[string]int // what the failures were: an HTTP status, or "neterr" for a transport error
}

func (s *stats) add(d time.Duration, ok bool, tag string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !ok {
		s.errs++
		if s.codes == nil {
			s.codes = map[string]int{}
		}
		s.codes[tag]++
		return
	}
	s.lat = append(s.lat, d)
}

// label names the outcome of a request for the error histogram.
func label(code int, err error) string {
	if err != nil {
		return "neterr"
	}
	return strconv.Itoa(code)
}

func (s *stats) summary() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := append([]time.Duration(nil), s.lat...)
	sort.Slice(l, func(i, j int) bool { return l[i] < l[j] })
	pick := func(q float64) float64 {
		if len(l) == 0 {
			return 0
		}
		idx := int(q * float64(len(l)-1))
		return float64(l[idx].Microseconds()) / 1000
	}
	max := 0.0
	if len(l) > 0 {
		max = float64(l[len(l)-1].Microseconds()) / 1000
	}
	return map[string]any{"count": len(l), "errors": s.errs, "codes": s.codes, "p50_ms": pick(0.50), "p90_ms": pick(0.90), "p99_ms": pick(0.99), "max_ms": max}
}

// timeline buckets every measured operation by the second it started in, across all tenants.
type bucket struct {
	ops, errs int
	sumMS     float64
	maxMS     float64
}

var (
	tlMu sync.Mutex
	tl   = map[int]*bucket{}
)

func tlAdd(statsFrom, began time.Time, d time.Duration, ok bool) {
	idx := int(began.Sub(statsFrom).Seconds())
	tlMu.Lock()
	defer tlMu.Unlock()
	b := tl[idx]
	if b == nil {
		b = &bucket{}
		tl[idx] = b
	}
	b.ops++
	if !ok {
		b.errs++
		return
	}
	ms := float64(d.Microseconds()) / 1000
	b.sumMS += ms
	if ms > b.maxMS {
		b.maxMS = ms
	}
}

type tenantCfg struct {
	id      int
	rate    float64 // operations per second across all workers; 0 means unthrottled
	workers int
	payload int
}

type tenant struct {
	cfg    tenantCfg
	base   string
	client *http.Client
	token  string
	ops    map[string]*stats
}

func (t *tenant) do(method, path string, body []byte) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, t.base+path, rdr)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+t.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data, nil
}

func (t *tenant) waitReady(limit time.Duration) error {
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if code, _, err := t.do("GET", "/readyz", nil); err == nil && code == 200 {
			return nil
		}
		time.Sleep(2 * time.Second)
	}
	return fmt.Errorf("tenant %d not ready after %s", t.cfg.id, limit)
}

func (t *tenant) reset() {
	t.do("POST", "/api/v1/namespaces", []byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"load"}}`))
	// Start every run from an empty namespace: delete the collection, then confirm it is really empty
	// (a leftover object would make a later create fail with 409 and pollute the measurement).
	deadline := time.Now().Add(120 * time.Second)
	for time.Now().Before(deadline) {
		t.do("DELETE", "/api/v1/namespaces/load/configmaps", nil)
		code, data, err := t.do("GET", "/api/v1/namespaces/load/configmaps?limit=1", nil)
		if err == nil && code == 200 {
			var l struct {
				Items []json.RawMessage `json:"items"`
			}
			if json.Unmarshal(data, &l) == nil && len(l.Items) == 0 {
				return
			}
		}
		time.Sleep(time.Second)
	}
	fmt.Fprintf(os.Stderr, "tenant %d: namespace load was not empty after 120s\n", t.cfg.id)
}

func cmBody(name string, payload string, rv string) []byte {
	meta := map[string]any{"name": name, "annotations": map[string]string{"spike/t": strconv.FormatInt(time.Now().UnixNano(), 10)}}
	if rv != "" {
		meta["resourceVersion"] = rv
	}
	b, _ := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta, "data": map[string]string{"p": payload}})
	return b
}

func (t *tenant) worker(w int, start, statsFrom, deadline time.Time, wg *sync.WaitGroup) {
	defer wg.Done()
	rng := rand.New(rand.NewSource(int64(t.cfg.id*1000 + w)))
	payload := strings.Repeat("x", t.cfg.payload)
	var names []string
	n := 0
	var interval time.Duration
	if t.cfg.rate > 0 {
		interval = time.Duration(float64(time.Second) * float64(t.cfg.workers) / t.cfg.rate)
	}
	next := start
	record := func(op string, began time.Time, ok bool, tag string) {
		if began.Before(statsFrom) {
			return
		}
		t.ops[op].add(time.Since(began), ok, tag)
		tlAdd(statsFrom, began, time.Since(began), ok)
	}
	for time.Now().Before(deadline) {
		if interval > 0 {
			next = next.Add(interval)
			if d := time.Until(next); d > 0 {
				time.Sleep(d)
			} else if d < -time.Second {
				next = time.Now() // do not burst to catch up
			}
		}
		r := rng.Intn(100)
		switch {
		case r < 40 || len(names) == 0: // create
			n++
			name := fmt.Sprintf("cm-%d-%d-%d", t.cfg.id, w, n)
			began := time.Now()
			code, _, err := t.do("POST", "/api/v1/namespaces/load/configmaps", cmBody(name, payload, ""))
			ok := err == nil && code/100 == 2
			record("create", began, ok, label(code, err))
			if ok {
				names = append(names, name)
			}
		case r < 65: // get
			began := time.Now()
			code, _, err := t.do("GET", "/api/v1/namespaces/load/configmaps/"+names[rng.Intn(len(names))], nil)
			record("get", began, err == nil && code/100 == 2, label(code, err))
		case r < 85: // update (the preceding GET is not timed)
			name := names[rng.Intn(len(names))]
			code, data, err := t.do("GET", "/api/v1/namespaces/load/configmaps/"+name, nil)
			if err != nil || code != 200 {
				continue
			}
			var obj struct {
				Metadata struct {
					ResourceVersion string `json:"resourceVersion"`
				} `json:"metadata"`
			}
			json.Unmarshal(data, &obj)
			began := time.Now()
			code, _, err = t.do("PUT", "/api/v1/namespaces/load/configmaps/"+name, cmBody(name, payload, obj.Metadata.ResourceVersion))
			record("update", began, err == nil && code/100 == 2, label(code, err))
		case r < 95: // list
			began := time.Now()
			code, _, err := t.do("GET", "/api/v1/namespaces/load/configmaps?limit=50", nil)
			record("list", began, err == nil && code/100 == 2, label(code, err))
		default: // delete
			i := rng.Intn(len(names))
			name := names[i]
			names = append(names[:i], names[i+1:]...)
			began := time.Now()
			code, _, err := t.do("DELETE", "/api/v1/namespaces/load/configmaps/"+name, nil)
			record("delete", began, err == nil && code/100 == 2, label(code, err))
		}
	}
}

// watch measures how long after creation a watcher sees the object (annotation spike/t).
func (t *tenant) watch(statsFrom, deadline time.Time, wg *sync.WaitGroup) {
	defer wg.Done()
	client := &http.Client{Transport: t.client.Transport} // no overall timeout: the stream is long-lived
	req, _ := http.NewRequest("GET", t.base+"/api/v1/namespaces/load/configmaps?watch=true", nil)
	req.Header.Set("Authorization", "Bearer "+t.token)
	resp, err := client.Do(req)
	if err != nil {
		t.ops["watch_lag"].add(0, false, "neterr")
		return
	}
	defer resp.Body.Close()
	go func() { time.Sleep(time.Until(deadline) + 2*time.Second); resp.Body.Close() }()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var ev struct {
			Type   string `json:"type"`
			Object struct {
				Metadata struct {
					Annotations map[string]string `json:"annotations"`
				} `json:"metadata"`
			} `json:"object"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.Type != "ADDED" {
			continue
		}
		ts, err := strconv.ParseInt(ev.Object.Metadata.Annotations["spike/t"], 10, 64)
		if err != nil {
			continue
		}
		began := time.Unix(0, ts)
		if began.Before(statsFrom) {
			continue
		}
		t.ops["watch_lag"].add(time.Since(began), true, "ok")
	}
}

func parseTenants(spec string) []int {
	var out []int
	for _, part := range strings.Split(spec, ",") {
		if lo, hi, ok := strings.Cut(part, "-"); ok {
			a, _ := strconv.Atoi(lo)
			b, _ := strconv.Atoi(hi)
			for i := a; i <= b; i++ {
				out = append(out, i)
			}
		} else if v, err := strconv.Atoi(part); err == nil {
			out = append(out, v)
		}
	}
	return out
}

// parseNoisy reads "3:rate=0,workers=32,payload=200000" into overrides for tenant 3.
func parseNoisy(spec string, cfgs map[int]*tenantCfg) {
	if spec == "" {
		return
	}
	idStr, rest, _ := strings.Cut(spec, ":")
	id, _ := strconv.Atoi(idStr)
	c, ok := cfgs[id]
	if !ok {
		return
	}
	for _, kv := range strings.Split(rest, ",") {
		k, v, _ := strings.Cut(kv, "=")
		switch k {
		case "rate":
			c.rate, _ = strconv.ParseFloat(v, 64)
		case "workers":
			c.workers, _ = strconv.Atoi(v)
		case "payload":
			c.payload, _ = strconv.Atoi(v)
		}
	}
}

func main() {
	tenantsFlag := flag.String("tenants", "1", "tenant ids, e.g. 1-10 or 1,3,5")
	duration := flag.Duration("duration", 60*time.Second, "measured duration (after warmup)")
	warmup := flag.Duration("warmup", 10*time.Second, "warmup excluded from statistics")
	rate := flag.Float64("rate", 50, "operations per second per tenant (0 = unthrottled)")
	workers := flag.Int("workers", 4, "concurrent workers per tenant")
	payload := flag.Int("payload", 1024, "bytes of data per ConfigMap")
	noisy := flag.String("noisy", "", "make one tenant noisy, e.g. 3:rate=0,workers=32,payload=100000")
	tokenFile := flag.String("token-file", "/auth/token", "file holding the bearer token")
	service := flag.String("service", "tenant-%d.spike-dspool.svc:6443", "tenant apiserver address format")
	label := flag.String("label", "", "free-form label copied into the output")
	flag.Parse()

	tokBytes, err := os.ReadFile(*tokenFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cannot read token:", err)
		os.Exit(1)
	}
	token := strings.TrimSpace(string(tokBytes))

	cfgs := map[int]*tenantCfg{}
	var ids []int
	for _, id := range parseTenants(*tenantsFlag) {
		cfgs[id] = &tenantCfg{id: id, rate: *rate, workers: *workers, payload: *payload}
		ids = append(ids, id)
	}
	parseNoisy(*noisy, cfgs)

	tr := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, MaxIdleConnsPerHost: 64, MaxConnsPerHost: 0}
	tenants := map[int]*tenant{}
	for _, id := range ids {
		t := &tenant{cfg: *cfgs[id], base: "https://" + fmt.Sprintf(*service, id), token: token,
			client: &http.Client{Transport: tr, Timeout: 30 * time.Second}, ops: map[string]*stats{}}
		for _, op := range []string{"create", "get", "update", "list", "delete", "watch_lag"} {
			t.ops[op] = &stats{}
		}
		tenants[id] = t
	}

	fmt.Fprintf(os.Stderr, "waiting for %d tenant apiservers...\n", len(ids))
	var rg sync.WaitGroup
	for _, t := range tenants {
		rg.Add(1)
		go func(t *tenant) {
			defer rg.Done()
			if err := t.waitReady(180 * time.Second); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			t.reset()
		}(t)
	}
	rg.Wait()

	start := time.Now()
	statsFrom := start.Add(*warmup)
	deadline := statsFrom.Add(*duration)
	fmt.Fprintf(os.Stderr, "running: %d tenants, %v warmup + %v measured, rate %.0f/s/tenant\n", len(ids), *warmup, *duration, *rate)
	var wg sync.WaitGroup
	for _, t := range tenants {
		wg.Add(1)
		go t.watch(statsFrom, deadline, &wg)
		for w := 0; w < t.cfg.workers; w++ {
			wg.Add(1)
			go t.worker(w, start, statsFrom, deadline, &wg)
		}
	}
	wg.Wait()

	out := map[string]any{"label": *label, "tenants_count": len(ids), "duration_s": duration.Seconds(), "tenants": map[string]any{}}
	for _, id := range ids {
		t := tenants[id]
		ts := map[string]any{"config": map[string]any{"rate": t.cfg.rate, "workers": t.cfg.workers, "payload": t.cfg.payload}}
		for op, s := range t.ops {
			ts[op] = s.summary()
		}
		out["tenants"].(map[string]any)[strconv.Itoa(id)] = ts
	}
	var tline []map[string]any
	tlMu.Lock()
	var keys []int
	for k := range tl {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	for _, k := range keys {
		b := tl[k]
		mean := 0.0
		if b.ops-b.errs > 0 {
			mean = b.sumMS / float64(b.ops-b.errs)
		}
		tline = append(tline, map[string]any{"t": k, "ops": b.ops, "errors": b.errs, "mean_ms": mean, "max_ms": b.maxMS})
	}
	tlMu.Unlock()
	out["timeline"] = tline
	enc, _ := json.Marshal(out)
	fmt.Println(string(enc))
}
