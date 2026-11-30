package db

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ProtectBindParameters prepares a transaction before any request-derived identifying data is
// sent. Callers must use the extended query protocol. A pool with a tracer is unsuitable because
// pgx passes bind arguments to the tracer before encoding them.
func ProtectBindParameters(ctx context.Context, tx pgx.Tx) error {
	if tx.Conn().Config().Tracer != nil {
		return errors.New("database query tracing is enabled")
	}
	var safe bool
	err := tx.QueryRow(ctx, `
		SELECT (current_setting('log_parameter_max_length') = '0'
		        OR (current_setting('log_statement') = 'none'
		            AND current_setting('log_duration') = 'off'
		            AND current_setting('log_min_duration_statement') = '-1'
		            AND current_setting('log_min_duration_sample') = '-1'
		            AND current_setting('log_transaction_sample_rate') = '0'))
		   AND NOT coalesce(current_setting('pgaudit.log_parameter', true)::boolean, false)
		   AND set_config('log_parameter_max_length_on_error', '0', true) = '0'
	`).Scan(&safe)
	if err != nil || !safe {
		return errors.New("database bind parameter protection unavailable")
	}
	return nil
}
