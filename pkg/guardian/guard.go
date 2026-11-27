package guardian

import (
	"context"
	"time"

	"github.com/tailorg664/flagsmith-guardian/internal/remediator"
)

type Rule = remediator.SLORule

type Options struct {
	ServerKey       string
	MgmtToken       string
	EnvKey          string
	BaseURL         string
	RefreshInterval time.Duration
	DefaultFlags    map[string]string
	Rules           []Rule
}

// Guard is the high-level developer abstraction combining Flagsmith evaluation,
// OTel instrumentation, resilience fallback, and SLO auto-remediation.
type Guard struct {
	client  *Client
	engines map[string]*remediator.Engine
}

func Start(ctx context.Context, opts Options) (*Guard, error) {
	client, err := New(ctx, Config{
		ServerKey:       opts.ServerKey,
		BaseURL:         opts.BaseURL,
		RefreshInterval: opts.RefreshInterval,
		DefaultFallback: opts.DefaultFlags,
	})
	if err != nil {
		return nil, err
	}

	engines := make(map[string]*remediator.Engine)
	if opts.MgmtToken != "" && opts.EnvKey != "" {
		admin := remediator.NewAdminClient(opts.BaseURL, opts.MgmtToken, opts.EnvKey)
		for _, r := range opts.Rules {
			engines[r.FlagKey] = remediator.NewEngine(admin, r)
		}
	}

	return &Guard{
		client:  client,
		engines: engines,
	}, nil
}

func (g *Guard) Client() *Client { return g.client }

func (g *Guard) Stats() map[string][]remediator.VariantStats {
	out := make(map[string][]remediator.VariantStats, len(g.engines))
	for k, eng := range g.engines {
		out[k] = eng.Snapshot()
	}
	return out
}