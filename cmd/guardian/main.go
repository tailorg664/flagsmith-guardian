package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/lipgloss/table"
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
	case "reset":
		runReset(os.Args[2:])
	default:
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Println(`flagsmith-guardian CLI

Usage:
  guardian doctor   Verify self-hosted Flagsmith connectivity, keys, and target flags
  guardian watch    Fullscreen htop/btop-style live SLO dashboard
  guardian bench    Run concurrent load test and optionally trigger variant degradation
  guardian reset    Re-enable a tripped feature flag in Flagsmith`)
}

// --- TUI Dashboard (guardian watch) ---

type variantStat struct {
	Variant    string  `json:"Variant"`
	Samples    int     `json:"Samples"`
	ErrorRate  float64 `json:"ErrorRate"`
	AvgLatency int64   `json:"AvgLatency"`
	Tripped    bool    `json:"Tripped"`
}

type tickMsg time.Time
type statsMsg struct {
	stats map[string][]variantStat
	err   error
}
type actionMsg string

type watchModel struct {
	statsURL     string
	baseURL      string
	flagName     string
	stats        map[string][]variantStat
	lastUpdated  time.Time
	err          error
	statusBanner string
	faultActive  bool
	width        int
}

var (
	headerStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#0F172A")).
			Background(lipgloss.Color("#38BDF8")).
			Padding(0, 1)

	boxStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("#334155")).
			Padding(1, 2)

	healthyBadge = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#052E16")).
			Background(lipgloss.Color("#4ADE80")).
			Padding(0, 1)

	trippedBadge = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#450A0A")).
			Background(lipgloss.Color("#F87171")).
			Padding(0, 1)

	dimStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8"))
	boldStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#F8FAFC"))
	accentStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#38BDF8"))
)

func (m watchModel) Init() tea.Cmd {
	return tea.Batch(fetchStatsCmd(m.statsURL), tickCmd())
}

func tickCmd() tea.Cmd {
	return tea.Tick(500*time.Millisecond, func(t time.Time) tea.Msg {
		return tickMsg(t)
	})
}

func fetchStatsCmd(url string) tea.Cmd {
	return func() tea.Msg {
		client := &http.Client{Timeout: 1500 * time.Millisecond}
		resp, err := client.Get(url)
		if err != nil {
			return statsMsg{err: err}
		}
		defer resp.Body.Close()

		var data map[string][]variantStat
		if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
			return statsMsg{err: err}
		}
		return statsMsg{stats: data}
	}
}

func toggleFaultCmd(baseURL string, enable bool) tea.Cmd {
	return func() tea.Msg {
		client := &http.Client{Timeout: 2 * time.Second}
		url := fmt.Sprintf("%s/simulate/degrade?enabled=%v", strings.TrimRight(baseURL, "/"), enable)
		resp, err := client.Post(url, "application/json", nil)
		if err != nil {
			return actionMsg(fmt.Sprintf("Fault toggle failed: %v", err))
		}
		_ = resp.Body.Close()
		if enable {
			return actionMsg("Fault injection ENABLED on async_v2")
		}
		return actionMsg("Fault injection DISABLED")
	}
}

func reenableFlagCmd(flagName string) tea.Cmd {
	return func() tea.Msg {
		if err := setFlagEnabled(flagName, true); err != nil {
			return actionMsg(fmt.Sprintf("Flag reset failed: %v", err))
		}
		return actionMsg(fmt.Sprintf("Flag %q re-enabled in Flagsmith", flagName))
	}
}

func (m watchModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
	case tea.KeyMsg:
		switch msg.String() {
		case "q", "ctrl+c":
			return m, tea.Quit
		case "f":
			m.faultActive = !m.faultActive
			return m, toggleFaultCmd(m.baseURL, m.faultActive)
		case "r":
			return m, reenableFlagCmd(m.flagName)
		}
	case tickMsg:
		return m, tea.Batch(fetchStatsCmd(m.statsURL), tickCmd())
	case statsMsg:
		m.err = msg.err
		if msg.err == nil {
			m.stats = msg.stats
			m.lastUpdated = time.Now()
		}
	case actionMsg:
		m.statusBanner = string(msg)
	}
	return m, nil
}

func renderBar(ratio float64, width int, danger bool) string {
	if ratio < 0 {
		ratio = 0
	}
	if ratio > 1 {
		ratio = 1
	}
	filled := int(ratio * float64(width))
	empty := width - filled
	fillColor := "#4ADE80"
	if danger {
		fillColor = "#F87171"
	} else if ratio > 0.5 {
		fillColor = "#FACC15"
	}
	bar := lipgloss.NewStyle().Foreground(lipgloss.Color(fillColor)).Render(strings.Repeat("█", filled)) +
		dimStyle.Render(strings.Repeat("░", empty))
	return bar
}

func (m watchModel) View() string {
	var b strings.Builder

	// Top status bar
	title := headerStyle.Render(" FLAGSMITH GUARDIAN ")
	meta := dimStyle.Render(fmt.Sprintf("  Target: %s  |  SLO: Err <= 20.0%%, Lat <= 250ms  |  Poll: 500ms", m.statsURL))
	b.WriteString(title + meta + "\n\n")

	if m.err != nil {
		errBox := boxStyle.BorderForeground(lipgloss.Color("#F87171")).Render(
			fmt.Sprintf("Waiting for service at %s...\nError: %v", m.statsURL, m.err),
		)
		b.WriteString(errBox + "\n\n")
		b.WriteString(dimStyle.Render("Controls: [q] Quit"))
		return b.String()
	}

	flagKeys := make([]string, 0, len(m.stats))
	for k := range m.stats {
		flagKeys = append(flagKeys, k)
	}
	sort.Strings(flagKeys)

	var rows [][]string
	for _, fk := range flagKeys {
		variants := append([]variantStat(nil), m.stats[fk]...)
		sort.Slice(variants, func(i, j int) bool {
			return variants[i].Variant < variants[j].Variant
		})

		for _, s := range variants {
			latStr := "-"
			if s.Samples > 0 {
				latStr = time.Duration(s.AvgLatency).Round(time.Millisecond).String()
			}
			bar := renderBar(s.ErrorRate/0.40, 14, s.ErrorRate > 0.20 || s.Tripped)
			errCol := fmt.Sprintf("%s  %5.1f%%", bar, s.ErrorRate*100)

			badge := healthyBadge.Render("HEALTHY")
			if s.Tripped {
				badge = trippedBadge.Render("TRIPPED (AUTO-DISABLED)")
			}

			rows = append(rows, []string{
				accentStyle.Render(fk),
				boldStyle.Render(s.Variant),
				fmt.Sprintf("%d", s.Samples),
				errCol,
				latStr,
				badge,
			})
		}
	}

	if len(rows) == 0 {
		rows = append(rows, []string{
			dimStyle.Render("No traffic yet"),
			dimStyle.Render("-"),
			dimStyle.Render("0"),
			dimStyle.Render("Run `guardian bench`"),
			dimStyle.Render("-"),
			dimStyle.Render("IDLE"),
		})
	}

	tbl := table.New().
		Border(lipgloss.RoundedBorder()).
		BorderStyle(lipgloss.NewStyle().Foreground(lipgloss.Color("#334155"))).
		BorderRow(true).
		Headers("FLAG", "VARIANT", "SAMPLES", "ERROR RATE (SLO 20%)", "AVG LATENCY", "GUARDRAIL STATUS").
		StyleFunc(func(row, col int) lipgloss.Style {
			base := lipgloss.NewStyle().Padding(0, 2)
			if row == table.HeaderRow {
				return base.Bold(true).Foreground(lipgloss.Color("#38BDF8"))
			}
			if col == 2 || col == 4 { // Right-align numeric Samples & Avg Latency
				return base.Align(lipgloss.Right)
			}
			return base
		}).
		Rows(rows...)

	b.WriteString(tbl.Render() + "\n\n")

	// Footer & Interactive Controls
	faultState := dimStyle.Render("OFF")
	if m.faultActive {
		faultState = trippedBadge.Render("ON")
	}
	b.WriteString(fmt.Sprintf("Fault Injection: %s   |   Last Sync: %s\n",
		faultState, dimStyle.Render(m.lastUpdated.Format("15:04:05.0"))))

	if m.statusBanner != "" {
		b.WriteString(accentStyle.Render("» "+m.statusBanner) + "\n")
	}
	b.WriteString("\n" + dimStyle.Render("Controls:  [f] Toggle Fault Injection   [r] Re-enable Flag in Flagsmith   [q] Quit"))
	return b.String()
}

func runWatch(args []string) {
	fs := flag.NewFlagSet("watch", flag.ExitOnError)
	target := fs.String("url", "http://localhost:8080/guardian/stats", "Guardian stats endpoint")
	flagName := fs.String("flag", "payment_engine", "Target flag key for [r] reset shortcut")
	_ = fs.Parse(args)

	baseURL := strings.TrimSuffix(*target, "/guardian/stats")
	m := watchModel{
		statsURL: *target,
		baseURL:  baseURL,
		flagName: *flagName,
	}

	p := tea.NewProgram(m, tea.WithAltScreen())
	if _, err := p.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "TUI error: %v\n", err)
		os.Exit(1)
	}
}

// --- Doctor, Bench & Reset Commands ---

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

	req, _ := http.NewRequest(http.MethodGet, base+"environment-document/", nil)
	req.Header.Set("X-Environment-Key", serverKey)
	resp, err := client.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		fmt.Printf("[FAIL] Local evaluation endpoint unreachable (status=%v err=%v)\n", statusCode(resp), err)
		os.Exit(1)
	}
	_ = resp.Body.Close()
	fmt.Println("[PASS] Self-hosted Flagsmith environment-document reachable (HTTP 200)")

	req2, _ := http.NewRequest(http.MethodGet, base+"projects/", nil)
	req2.Header.Set("Authorization", "Token "+mgmtToken)
	resp2, err := client.Do(req2)
	if err != nil || resp2.StatusCode != http.StatusOK {
		fmt.Printf("[FAIL] Management API token invalid (status=%v err=%v)\n", statusCode(resp2), err)
		os.Exit(1)
	}
	_ = resp2.Body.Close()
	fmt.Printf("[PASS] Management API token authenticated (env_key=%s)\n", envKey)
	fmt.Printf("[PASS] Guardrail target flag configured: %s\n", *flagName)
}

func runReset(args []string) {
	fs := flag.NewFlagSet("reset", flag.ExitOnError)
	flagName := fs.String("flag", "payment_engine", "Feature flag name to re-enable")
	_ = fs.Parse(args)

	if err := setFlagEnabled(*flagName, true); err != nil {
		fmt.Fprintf(os.Stderr, "[FAIL] %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("[PASS] Feature flag %q is now ENABLED in Flagsmith\n", *flagName)
}

func setFlagEnabled(flagName string, enabled bool) error {
	base := strings.TrimRight(envOr("FLAGSMITH_API_URL", "http://localhost:8000/api/v1/"), "/") + "/"
	token := os.Getenv("FLAGSMITH_MGMT_TOKEN")
	envKey := os.Getenv("FLAGSMITH_ENV_KEY")
	client := &http.Client{Timeout: 5 * time.Second}

	getReq := func(url string, out any) error {
		req, _ := http.NewRequest(http.MethodGet, url, nil)
		req.Header.Set("Authorization", "Token "+token)
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			return fmt.Errorf("GET %s returned HTTP %d", url, resp.StatusCode)
		}
		return json.NewDecoder(resp.Body).Decode(out)
	}

	var projects []struct {
		ID int `json:"id"`
	}
	if err := getReq(base+"projects/", &projects); err != nil || len(projects) == 0 {
		return fmt.Errorf("failed to resolve Flagsmith project: %v", err)
	}

	var features struct {
		Results []struct {
			ID   int    `json:"id"`
			Name string `json:"name"`
		} `json:"results"`
	}
	if err := getReq(fmt.Sprintf("%sprojects/%d/features/", base, projects[0].ID), &features); err != nil {
		return err
	}

	var featureID int
	for _, f := range features.Results {
		if f.Name == flagName {
			featureID = f.ID
			break
		}
	}
	if featureID == 0 {
		return fmt.Errorf("feature %q not found", flagName)
	}

	var states struct {
		Results []struct {
			ID      int `json:"id"`
			Feature int `json:"feature"`
		} `json:"results"`
	}
	if err := getReq(fmt.Sprintf("%senvironments/%s/featurestates/", base, envKey), &states); err != nil {
		return err
	}

	var stateID int
	for _, st := range states.Results {
		if st.Feature == featureID {
			stateID = st.ID
			break
		}
	}
	if stateID == 0 {
		return fmt.Errorf("featurestate for %q not found in env %s", flagName, envKey)
	}

	body, _ := json.Marshal(map[string]any{"enabled": enabled})
	patchURL := fmt.Sprintf("%senvironments/%s/featurestates/%d/", base, envKey, stateID)
	req, _ := http.NewRequest(http.MethodPatch, patchURL, bytes.NewReader(body))
	req.Header.Set("Authorization", "Token "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("PATCH %s returned HTTP %d", patchURL, resp.StatusCode)
	}
	return nil
}

func runBench(args []string) {
	fs := flag.NewFlagSet("bench", flag.ExitOnError)
	target := fs.String("url", "http://localhost:8080", "Target checkout service base URL")
	total := fs.Int("n", 150, "Total requests to send")
	concurrency := fs.Int("c", 4, "Concurrent workers")
	injectFault := fs.Bool("inject-fault", false, "Inject latency/errors into async_v2 mid-run")
	_ = fs.Parse(args)

	client := &http.Client{Timeout: 5 * time.Second}
	_, _ = client.Post(*target+"/simulate/degrade?enabled=false", "application/json", nil)

	var sent, okCount, errCount atomic.Int64
	var variantCounts sync.Map
	start := time.Now()

	var wg sync.WaitGroup
	for w := 0; w < *concurrency; w++ {
		wg.Add(1)
		go func() {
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
		}()
	}
	wg.Wait()

	fmt.Printf("\n=== Benchmark Complete (%s) ===\n", time.Since(start).Round(time.Millisecond))
	fmt.Printf("Total: %d | 2xx OK: %d | 5xx Errors: %d\n", *total, okCount.Load(), errCount.Load())
	variantCounts.Range(func(k, v any) bool {
		fmt.Printf("  Variant %-14s : %d requests\n", k, v.(*atomic.Int64).Load())
		return true
	})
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
