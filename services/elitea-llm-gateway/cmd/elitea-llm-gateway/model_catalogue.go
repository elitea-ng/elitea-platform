package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/cost"
	gatewaymetrics "github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/metrics"
)

// modelCatalogueSQL reads the model names of the configured catalogue, the
// set the model label of the gateway's provider families is limited to
// (ADR-0058 E8.22). The table is global (the scheduler's price sync and
// platform administrators write it; no project does), and the read is
// bounded by MaxCatalogueRead.
const modelCatalogueSQL = `SELECT DISTINCT model_name FROM gateway.gateway_models
 WHERE model_name IS NOT NULL ORDER BY model_name LIMIT $1`

// modelCatalogueInterval is how often the catalogue is read again: the price
// cache lifetime, so a model an administrator adds is labelled about when it
// is priced.
const modelCatalogueInterval = cost.DefaultCacheTTL

// catalogueQuerier is the pool, or a test double.
type catalogueQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// loadModelCatalogue reads the catalogue's model names and admits them to
// the model label. It answers how many were admitted. On an error the
// previous set stays.
func loadModelCatalogue(ctx context.Context, q catalogueQuerier) (int, error) {
	rows, err := q.Query(ctx, modelCatalogueSQL, gatewaymetrics.MaxCatalogueRead)
	if err != nil {
		return 0, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	return gatewaymetrics.SetModelCatalogue(names), nil
}

// runModelCatalogueSync loads the catalogue now and every
// modelCatalogueInterval until ctx ends. Without a database no model is
// admitted and every model label is "other". A failed read is logged and
// keeps the previous set; it never touches a request.
func runModelCatalogueSync(ctx context.Context, q catalogueQuerier, logger *slog.Logger) {
	if q == nil {
		return
	}
	load := func() {
		readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		n, err := loadModelCatalogue(readCtx, q)
		if err != nil {
			if ctx.Err() == nil {
				logger.Warn("model catalogue read for the metrics model label failed; the previous set stays", "err", err)
			}
			return
		}
		logger.Debug("model catalogue loaded for the metrics model label", "models", n)
	}
	load()
	ticker := time.NewTicker(modelCatalogueInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			load()
		}
	}
}
