package main

import (
	"context"
	"log/slog"

	"github.com/toise-dev/toise/internal/metrics"
)

// logMaintFailure reports a failed maintenance pass. A pass cut by shutdown
// is not a failure, so context.Canceled is logged at Info rather than Error.
func logMaintFailure(ctx context.Context, logger *slog.Logger, msg string, err error, attrs ...any) {
	if metrics.CutByShutdown(ctx, err) {
		logger.Info(msg+" (interrupted by shutdown)", append(attrs, "err", err)...)
		return
	}
	logger.Error(msg, append(attrs, "err", err)...)
}
