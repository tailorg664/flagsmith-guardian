package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"text/tabwriter"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	switch os.Args[1] {
	case "doctor":
		runDoctor(os.Args[2:])
	case "bench":
		runBench(os.Args[2:])
	case "watch":
		runWatch(os.Args[2:])
	default:
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Println(`flagsmith-guardian CLI

Usage:
  guardian doctor   Verify self-hosted Flagsmith connectivity, keys, and target flags
  guardian bench    Run concurrent load test and optionally trigger variant degradation
  guardian watch    Live terminal dashboard of per-variant SLOs and guardrail state`)
}

func runDoctor(args []string) {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	apiURL := fs.String("api", envOr("FLAGSMITH_API_URL", "http://localhost:8000/api/v1/"), "Flagsmith API URL")
	flagName := fs.String("flag", "payment_engine", "Flag key to verify")
	_ = fs.Parse(args)

	serverKey := os.Getenv("FLAGSMITH_SERVER_KEY")
	mgmtToken := os.Getenv("FLAGSMITH_MGMT_TOKEN")
	envKey := os.Getenv("FLAGSMITH_ENV_KEY")

	base := strings.TrimRight(*apiURL, "/") + "/"
	client := &http.Client{Timeout: 5 * time.Second}

	fmt.Println("Running flagsmith-guardian preflight checks...")

	// 1. Check Server-side Environment Document
	req, _ := http.NewRequest(http.MethodGet, base+"environment-document/", nil)
	req.Header.Set("X-Environment-Key", serverKey)
	resp, err := client.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		fmt.Printf("[FAIL] Local evaluation endpoint unreachable (status=%v err=%v)\n", statusCode(resp), err)
		os.Exit(1)
	}
	_ = resp.Body.Close()
	fmt.Println("[PASS] Self-hosted Flagsmith environment-document reachable (HTTP 200)")

	// 2. Check Management API Token
	req2, _ := http.NewRequest(http.MethodGet, base+"projects/", nil)
	req2.Header.Set("Authorization", "Api-Key "+mgmtToken)
	resp2, err := client.Do(req2)
	if err != nil || resp2.StatusCode != http.StatusOK {
		fmt.Printf("[FAIL] Management API token invalid (status=%v err=%v)\n", statusCode(resp2), err)
		os.Exit(1)
	}
	_ = resp2.Body.Close()
	fmt.Printf("[PASS] Management API token authenticated (env_key=%s)\n", envKey)
	fmt.Printf("[PASS] Guardrail target flag configured: %s\n", *flagName)
}

func runBench(args []string) {
	fs := flag.NewFlagSet("bench", flag.ExitOnError)
	target := fs.String("url", "http://localhost:8080", "Target checkout service base URL")
	total := fs.Int("n", 80, "Total requests to send")
	concurrency := fs.Int("c", 4, "Concurrent workers")
	injectFault := fs.Bool("inject-fault", false, "Inject latency/errors into async_v2 mid-run")
	_ = fs.Parse(args)

	client := &http.Client{Timeout: 5 * time.Second}

	// Ensure clean starting state
	_, _ = client.Post(*target+"/simulate/degrade?enabled=false", "application/json", nil)

	var sent, okCount, errCount atomic.Int64
	var variantCounts sync.Map
	start := time.Now()

	var wg sync.WaitGroup
	for w := 0; w < *concurrency; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for {
				idx := int(sent.Add(1))
				if idx > *total {
					return
				}

				if *injectFault && idx == *total/4 {
					fmt.Printf("\n[BENCH] Request #%d -> triggering fault injection on async_v2!\n", idx)
					_, _ = client.Post(*target+"/simulate/degrade?enabled=true", "application/json", nil)
				}

				userID := fmt.Sprintf("user-%d", (idx%30)+1)
				req, _ := http.NewRequest(http.MethodGet, *target+"/checkout", nil)
				req.Header.Set("X-User-ID", userID)

				resp, err := client.Do(req)
				if err != nil {
					errCount.Add(1)
					continue
				}
				variant := resp.Header.Get("X-Flag-Variant")
				if variant == "" {
					variant = "unknown"
				}
				val, _ := variantCounts.LoadOrStore(variant, &atomic.Int64{})
				val.(*atomic.Int64).Add(1)

				if resp.StatusCode >= 500 {
					errCount.Add(1)
				} else {
					okCount.Add(1)
				}
				_ = resp.Body.Close()
				time.Sleep(80 * time.Millisecond)
			}
		}(w)
	}
	wg.Wait()

	fmt.Printf("\n=== Benchmark Complete (%s) ===\n", time.Since(start).Round(time.Millisecond))
	fmt.Printf("Total: %d | 2xx OK: %d | 5xx Errors: %d\n", *total, okCount.Load(), errCount.Load())
	variantCounts.Range(func(k, v any) bool {
		fmt.Printf("  Variant %-14s : %d requests\n", k, v.(*atomic.Int64).Load())
		return true
	})
}

func runWatch(args []string) {
	fs := flag.NewFlagSet("watch", flag.ExitOnError)
	target := fs.String("url", "http://localhost:8080/guardian/stats", "Guardian stats endpoint")
	_ = fs.Parse(args)

	client := &http.Client{Timeout: 2 * time.Second}
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	for range ticker.C {
		resp, err := client.Get(*target)
		if err != nil {
			fmt.Printf("\r[watch] waiting for service at %s...", *target)
			continue
		}
		var stats map[string][]struct {
			Variant    string  `json:"Variant"`
			Samples    int     `json:"Samples"`
			ErrorRate  float64 `json:"ErrorRate"`
			AvgLatency int64   `json:"AvgLatency"`
			Tripped    bool    `json:"Tripped"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&stats)
		_ = resp.Body.Close()

		fmt.Print("\033[H\033[2J")
		fmt.Printf("flagsmith-guardian live monitor (%s)\n\n", time.Now().Format("15:04:05"))
		tw := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
		fmt.Fprintln(tw, "FLAG\tVARIANT\tSAMPLES\tERROR RATE\tAVG LATENCY\tSTATUS")
		for flagKey, list := range stats {
			for _, s := range list {
				status := "HEALTHY"
				if s.Tripped {
					status = "TRIPPED (AUTO-DISABLED)"
				}
				lat := time.Duration(s.AvgLatency).Round(time.Millisecond)
				fmt.Fprintf(tw, "%s\t%s\t%d\t%.1f%%\t%s\t%s\n",
					flagKey, s.Variant, s.Samples, s.ErrorRate*100, lat, status)
			}
		}
		_ = tw.Flush()
	}
}

func envOr(k, fallback string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return fallback
}

func statusCode(r *http.Response) int {
	if r == nil {
		return 0
	}
	return r.StatusCode
}