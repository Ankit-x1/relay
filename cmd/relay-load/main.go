// relay-load measures HTTP/SSE behavior, never token throughput.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync"
	"time"
)

type result struct {
	status         int
	duration, ttfb float64
	err            bool
	bytes          int64
}
type percentiles struct {
	P50 float64 `json:"p50"`
	P95 float64 `json:"p95"`
	P99 float64 `json:"p99"`
}

func quantiles(x []float64) percentiles {
	sort.Float64s(x)
	q := func(p float64) float64 {
		if len(x) == 0 {
			return 0
		}
		return x[int(math.Ceil(float64(len(x))*p))-1]
	}
	return percentiles{q(.5), q(.95), q(.99)}
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	endpoint := flag.String("url", "http://127.0.0.1:8080/v1/chat/completions", "full endpoint")
	model := flag.String("model", "llama3.1:latest", "configured model")
	n := flag.Int("n", 100, "total attempts, max 1000000")
	concurrency := flag.Int("c", 10, "concurrent requests, max 10000")
	timeout := flag.Duration("timeout", 2*time.Minute, "individual request timeout")
	noAuth := flag.Bool("no-auth", false, "explicitly omit authentication for DIRECT local backend tests")
	flag.Parse()
	if *n < 1 || *n > 1000000 || *concurrency < 1 || *concurrency > 10000 || *timeout <= 0 {
		return fmt.Errorf("invalid n, c, or timeout")
	}
	key := os.Getenv("RELAY_API_KEY")
	if key == "" && !*noAuth {
		return fmt.Errorf("set RELAY_API_KEY, or use -no-auth for a direct backend test")
	}
	body, _ := json.Marshal(map[string]any{"model": *model, "messages": []map[string]string{{"role": "user", "content": "Reply with a short explanation of a Go goroutine."}}, "stream": true, "max_tokens": 64})
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConns = *concurrency
	tr.MaxIdleConnsPerHost = *concurrency
	tr.MaxConnsPerHost = *concurrency
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: *timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	jobs := make(chan struct{})
	results := make(chan result, *concurrency)
	var wg sync.WaitGroup
	for w := 0; w < *concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range jobs {
				start := time.Now()
				r := result{}
				req, err := http.NewRequestWithContext(ctx, "POST", *endpoint, bytes.NewReader(body))
				if err != nil {
					r.err = true
					results <- r
					continue
				}
				req.Header.Set("Content-Type", "application/json")
				if !*noAuth {
					req.Header.Set("Authorization", "Bearer "+key)
				}
				resp, err := client.Do(req)
				if err != nil {
					r.err = true
					r.duration = time.Since(start).Seconds()
					results <- r
					continue
				}
				r.status = resp.StatusCode
				buf := make([]byte, 4096)
				tail := ""
				done := false
				for {
					n, e := resp.Body.Read(buf)
					if n > 0 {
						if r.bytes == 0 {
							r.ttfb = time.Since(start).Seconds()
						}
						r.bytes += int64(n)
						tail += string(buf[:n])
						if strings.Contains(tail, "data: [DONE]") {
							done = true
						}
						if len(tail) > 128 {
							tail = tail[len(tail)-128:]
						}
					}
					if e != nil {
						if e != io.EOF {
							r.err = true
						}
						break
					}
				}
				resp.Body.Close()
				r.duration = time.Since(start).Seconds()
				if r.status != 200 || !done {
					r.err = true
				}
				results <- r
			}
		}()
	}
	go func() {
		defer close(jobs)
		for i := 0; i < *n; i++ {
			select {
			case jobs <- struct{}{}:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() { wg.Wait(); close(results) }()
	start := time.Now()
	statuses := map[int]int{}
	var durations, first []float64
	attempts, failures := 0, 0
	var totalBytes int64
	for r := range results {
		attempts++
		statuses[r.status]++
		totalBytes += r.bytes
		if r.err {
			failures++
		} else {
			durations = append(durations, r.duration)
			if r.ttfb > 0 {
				first = append(first, r.ttfb)
			}
		}
	}
	elapsed := time.Since(start).Seconds()
	out := map[string]any{"model": *model, "concurrency": *concurrency, "attempts": attempts, "failures": failures, "statuses": statuses, "elapsed_seconds": elapsed, "attempts_per_second": float64(attempts) / elapsed, "successful_requests_per_second": float64(attempts-failures) / elapsed, "successful_duration_seconds": quantiles(durations), "successful_ttfb_seconds": quantiles(first), "response_bytes": totalBytes, "note": "TTFB is first body byte, not first token. Failed/truncated streams excluded from latency percentiles. No token throughput inferred. State whether backend was real or synthetic."}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		return err
	}
	if failures > 0 || attempts != *n {
		return fmt.Errorf("load run had failures or was interrupted")
	}
	return nil
}
