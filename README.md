<img src="assets/logo.png" alt="flagsmith-guardian logo" width="60" align="left" style="border-radius: 16px;" />

# Flagsmith-Guardian

**OpenTelemetry-native Go middleware, sliding-window SLO circuit breaker, and interactive CLI for Flagsmith.**

`flagsmith-guardian` bridges feature flag evaluation with live production telemetry. Instead of waiting for engineers to notice a degraded canary rollout, `flagsmith-guardian` monitors per-variant error rates and latencies in-process, automatically disables failing flags via the Flagsmith Management API, emits an audit span over OTLP, and routes traffic back to healthy baselines within seconds.

---

## How It Uses Flagsmith

1. **In-Process Local Evaluation (`environment-document/`):** Polls your Flagsmith environment document in the background and evaluates variants (`legacy_sync` vs `async_v2`) in memory-adding microseconds of overhead with zero network round-trips on the request path.
2. **3-Tier Control-Plane Resilience:** Resolves flags in strict fallback order—per-request `X-Flag-Override` headers $\rightarrow$ live Flagsmith local evaluation $\rightarrow$ last-known stale cache $\rightarrow$ compile-time defaults so your service stays online even if the Flagsmith API is unreachable.
3. **Closed-Loop Auto-Remediation (Management API):** When a variant breaches its sliding-window error rate or latency SLO, `flagsmith-guardian` authenticates against `/api/v1/environments/{env}/featurestates/{id}/` to toggle the flag **OFF** and records a `guardian.auto_remediation` OpenTelemetry span (`flag.auto_remediated=true`).

---

## Architecture

```text
Incoming HTTP Request (X-User-ID, optional X-Flag-Override)
       │
       ▼
┌─────────────────────────────────────────────────────────────┐
│  pkg/guardian — Guard.Protect HTTP Middleware               │
│   1. In-process Flagsmith Local Eval + Stale-Cache Fallback │
│   2. OpenTelemetry Span & Metric Recording (OTLP)           │
│   3. Handler Execution & Status/Latency Capture             │
└──────────────────────────────┬──────────────────────────────┘
                               │ (variant, status, duration)
                               ▼
┌─────────────────────────────────────────────────────────────┐
│  internal/remediator — Sliding-Window SLO Engine            │
│   • Prunes samples outside sliding window (e.g., 20s)       │
│   • Evaluates MinSamples + MaxErrorRate / MaxAvgLatency     │
└──────────────────────────────┬──────────────────────────────┘
                               │ SLO Breach!
                               ▼
┌─────────────────────────────────────────────────────────────┐
│  internal/remediator —  Flagsmith Admin API Client           │
│   • Disables flag via /api/v1/environments/{env}/...        │
│   • Emits guardian.auto_remediation audit span              │
└──────────────────────────────┬──────────────────────────────┘
                               │ Next SDK poll (2s)
                               ▼
       Subsequent traffic routes automatically to baseline
```

---

## Part 1: Integrating into Your Go Service

`pkg/guardian` and `cmd/guardian` have zero database or Jaeger runtime dependencies. They work with Flagsmith Cloud or any existing self-hosted Flagsmith instance, and export telemetry to any OpenTelemetry (OTLP) collector.

### 1. Install the Library & CLI
```Bash
go get [github.com/tailorg664/flagsmith-guardian](https://github.com/tailorg664/flagsmith-guardian)
go install [github.com/tailorg664/flagsmith-guardian/cmd/guardian@latest](https://github.com/tailorg664/flagsmith-guardian/cmd/guardian@latest)
```
(Ensure $(go env GOPATH)/bin is in your $PATH to invoke guardian directly.)

### 2. Wrap Your HTTP Handlers

```Go
package main

import (
	"context"
	"net/http"
	"os"
	"time"

	"[github.com/tailorg664/flagsmith-guardian/pkg/guardian](https://github.com/tailorg664/flagsmith-guardian/pkg/guardian)"
)

func main() {
	ctx := context.Background()

	guard, err := guardian.Start(ctx, guardian.Options{
		ServerKey:       os.Getenv("FLAGSMITH_SERVER_KEY"), // Server-side SDK key (ser.*)
		MgmtToken:       os.Getenv("FLAGSMITH_MGMT_TOKEN"), // Personal/Org Admin API token
		EnvKey:          os.Getenv("FLAGSMITH_ENV_KEY"),    // Client environment key
		BaseURL:         os.Getenv("FLAGSMITH_API_URL"),    // e.g. [https://edge.api.flagsmith.com/api/v1/](https://edge.api.flagsmith.com/api/v1/)
		RefreshInterval: 2 * time.Second,
		DefaultFlags: map[string]string{
			"payment_engine": "legacy_sync",
		},
		Rules: []guardian.Rule{
			{
				FlagKey:       "payment_engine",
				TargetVariant: "async_v2",
				Window:        20 * time.Second,
				MinSamples:    10,
				MaxErrorRate:  0.20, // Trip if >20% 5xx errors
				MaxAvgLatency: 250 * time.Millisecond,
			},
		},
	})
	if err != nil {
		panic(err)
	}
	defer guard.Shutdown(ctx)

	mux := http.NewServeMux()
	mux.Handle("/checkout", guard.Protect("payment_engine", func(r *http.Request) string {
		return r.Header.Get("X-User-ID")
	}, http.HandlerFunc(checkoutHandler)))

	http.ListenAndServe(":8080", mux)
}

func checkoutHandler(w http.ResponseWriter, r *http.Request) {
	variant := guardian.VariantFromContext(r.Context())
	if variant == "async_v2" {
		// Canary execution path
	}
	// Stable baseline execution path
}
```
### 3. Production Observability & Persistent Log Storage

Because `flagsmith-guardian` uses standard OpenTelemetry (OTLP) and structured logging
- Persistent Traces & Remediation Audits: Point `OTEL_EXPORTER_OTLP_ENDPOINT` to **Grafana Tempo, Honeycomb, Datadog,** or an **OpenTelemetry Collector** to persist `feature_flag.*` and `guardian.auto_remediation` spans.

- Structured Container Logs: `[GUARDRAIL TRIPPED]` and `[AUTO-REMEDIATED]` events emit to `stdout` for ingestion by **Grafana Loki, AWS CloudWatch**, or **ELK**.

## Part 2: Local Sandbox Setup (Quickstart)

The root `docker-compose.yml` spins up self-hosted **Flagsmith OSS** (`:8000`), **PostgreSQL** (for Flagsmith persistence), **Jaeger** (`:16686` for trace visualization), and the sample `checkout-api` (`:8080`).

### Step 1: Start Flagsmith & Jaeger
```Bash
docker compose up -d postgres flagsmith jaeger
```
1) Open Flagsmith at `http://localhost:8000` and register an account, organization, and project.

2) Inside your Development environment, create a multivariate feature flag named `payment_engine`:
    - Control Value: `legacy_sync`

    - Variation 1: `async_v2`(set weight to 50%)

    - Toggle `payment_engine` ON.

3) Copy `.env.example` to `.env` and populate your keys:
    ```Bash
    cp .env.example .env
    ```

    - `FLAGSMITH_SERVER_KEY` — Environment Server-side SDK Key (`ser.*`)

    - `FLAGSMITH_ENV_KEY` — Environment Client-side API Key

    - `FLAGSMITH_MGMT_TOKEN`— Account Personal API Token (used to disable tripped flags)

### Step 2: Start `checkout-api` & Verify Preflight Checks
```Bash
docker compose --env-file .env up -d checkout-api

set -a && source .env && set +a
guardian doctor
```
All three checks (`environment-document`, Management API auth, and `payment_engine` flag presence) should report `[PASS]`.

### Step 3: Trigger Canary Degradation & Auto-Remediation

Open two terminals with .env sourced:
```Bash
# Terminal 1: Launch the live htop-style SLO dashboard
guardian watch

# Terminal 2: Send 150 concurrent requests and inject faults into async_v2
guardian bench -n 150 -c 4 -inject-fault
```
1) Live TUI (`guardian watch`): Watch `async_v2`'s error bar cross `20.0%` and flip to `TRIPPED` (`AUTO-DISABLED`), while traffic routes cleanly to `legacy_sync` (`0.0%`errors).

2) Flagsmith UI (`http://localhost:8000`): Refresh the Features page to verify `payment_engine` was automatically toggled OFF.

3) Jaeger UI (`http://localhost:16686`): Select `checkout-api` to inspect failed `async_v2` spans alongside the guardian.`auto_remediation` (`flag.auto_remediated=true`) audit span.

4) Reset for Another Run: Press `[r]` inside `guardian watch` or run `guardian reset` to re-enable `payment_engine`.

## CLI Reference

| Command | Description |
| :--- | :--- |
| `guardian doctor` | Verifies Flagsmith local-evaluation reachability, Management API token permissions, and target flag configuration. |
| `guardian watch` | Opens the fullscreen TUI dashboard (`[f]` toggle fault injection, `[r]` re-enable flag in Flagsmith, `[q]` quit). |
| `guardian bench` | Runs concurrent load against `/checkout` (`-n 150 -c 4 -inject-fault`) to simulate canary degradation and rollback. |
| `guardian reset` | Re-enables a tripped feature flag in Flagsmith via the Management API. |

## Running Tests
```Bash
go test -v ./...
```
## License
Distributed under the [MIT License](LICENSE).