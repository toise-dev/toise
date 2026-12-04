package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/toise-dev/toise/internal/logship"
)

const logShipFinalTimeout = 10 * time.Second

type tailShipper interface {
	Ship(ctx context.Context, tenant string, src logship.EventSource) (int, error)
}

type shipTarget struct {
	Tenant string
	Source logship.EventSource
}

func shipFinalTails(sh tailShipper, targets []shipTarget, timeout time.Duration, logger *slog.Logger, onShipped func(tenant string, n int)) (shipped int, skipped []string) {
	// Background on purpose: the server context is already canceled at this
	// point, so deriving from it would make every Ship fail immediately.
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	for _, tgt := range targets {
		if ctx.Err() != nil {
			skipped = append(skipped, tgt.Tenant)
			continue
		}
		n, err := sh.Ship(ctx, tgt.Tenant, tgt.Source)
		if err != nil {
			logger.Warn("log tail not shipped at shutdown", "tenant", tgt.Tenant, "err", err)
			skipped = append(skipped, tgt.Tenant)
			continue
		}
		if n > 0 {
			logger.Info("log tail shipped at shutdown", "tenant", tgt.Tenant, "events", n)
			if onShipped != nil {
				onShipped(tgt.Tenant, n)
			}
			shipped += n
		}
	}
	if len(skipped) > 0 {
		logger.Warn("log shipping stopped at shutdown with tenants unshipped", "tenants", skipped, "timeout", timeout)
	}
	return shipped, skipped
}
