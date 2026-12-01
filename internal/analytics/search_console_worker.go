package analytics

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/manyforge/manyforge/internal/platform/db"
)

type searchJob struct {
	searchGrantScope
	Lease      uuid.UUID
	Property   string
	RefreshRef string
	CheckedAt  *time.Time
}

// Run synchronizes one finalized day per lease. Independent replicas can
// import different sites. Pausing briefly between jobs bounds provider load.
func (g *SearchConsole) Run(ctx context.Context, database *db.DB, logger *slog.Logger) {
	interval := time.NewTimer(0)
	defer interval.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-interval.C:
			jobCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
			work, err := g.syncNext(jobCtx, database)
			cancel()
			if err != nil && ctx.Err() == nil {
				// Never include provider bodies, SQL parameters, or query terms.
				logger.WarnContext(ctx, "search console import interrupted")
			}
			delay := 15 * time.Second
			if work {
				delay = 2 * time.Second
			}
			interval.Reset(delay)
		}
	}
}

func (g *SearchConsole) syncNext(ctx context.Context, database *db.DB) (bool, error) {
	var j searchJob
	err := database.WithTx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT * FROM analytics_search_claim()").Scan(
			&j.Root, &j.Business, &j.Site, &j.Attempt, &j.Lease, &j.Property, &j.RefreshRef, &j.CheckedAt)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	err = g.syncJob(ctx, database, j)
	if err != nil {
		stillRunning, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		failErr := database.WithTx(stillRunning, func(tx pgx.Tx) error {
			_, execErr := tx.Exec(stillRunning, "SELECT analytics_search_failed($1,$2)", j.Lease, errors.Is(err, errSearchGrant))
			return execErr
		})
		return true, errors.Join(err, failErr)
	}
	return true, nil
}

func (g *SearchConsole) syncJob(ctx context.Context, database *db.DB, j searchJob) error {
	refresh, err := g.unseal(j.searchGrantScope, "refresh", j.RefreshRef)
	if err != nil {
		return err
	}
	token, err := g.refresh(ctx, refresh)
	if err != nil {
		return err
	}
	if token.RefreshToken != refresh {
		ref, err := g.seal(j.searchGrantScope, "refresh", token.RefreshToken)
		if err != nil {
			return err
		}
		err = database.WithTx(ctx, func(tx pgx.Tx) error {
			return searchMutation(ctx, tx, "SELECT analytics_search_rotate($1,$2)", j.Lease, ref)
		})
		if err != nil {
			return err
		}
	}

	now := time.Now()
	check := j.CheckedAt == nil || now.Sub(*j.CheckedAt) >= 6*time.Hour
	var latest *time.Time
	if check {
		latest, err = g.latestDate(ctx, token.AccessToken, j.Property, now)
		if err != nil {
			return err
		}
	}
	var day *time.Time
	err = database.WithTx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT analytics_search_next($1,$2,$3)", j.Lease, latest, check).Scan(&day)
	})
	if err != nil || day == nil {
		return err
	}

	pages, pageCap, err := g.dayRows(ctx, token.AccessToken, j.Property, *day, "page", searchPageSize, searchDailyCap)
	if err != nil {
		return err
	}
	queries, queryCap, err := g.dayRows(ctx, token.AccessToken, j.Property, *day, "query", searchPageSize, searchDailyCap)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(append(pages, queries...))
	if err != nil {
		return err
	}
	return database.WithTx(ctx, func(tx pgx.Tx) error {
		_, execErr := tx.Exec(ctx, "SELECT analytics_search_finish($1,$2,$3,$4,$5,$6)",
			j.Lease, day, pageCap, queryCap, payload, googleSearchHosts)
		return execErr
	})
}

var googleSearchHosts = func() []string {
	hosts := make([]string, 0, len(channelRules.SearchHosts))
	for _, host := range channelRules.SearchHosts {
		if strings.HasPrefix(host, "google.") {
			hosts = append(hosts, host)
		}
	}
	return hosts
}()
