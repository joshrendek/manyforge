package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/manyforge/manyforge/internal/platform/errs"
	"github.com/manyforge/manyforge/internal/platform/httpx"
)

var errBrowserSigningUnavailable = errors.New("browser signing is unavailable")

type browserSigningStatus struct {
	Enabled bool   `json:"enabled"`
	Secret  string `json:"secret,omitempty"`
}

func (s *Service) browserSigningEnabled(ctx context.Context, principal, business, site uuid.UUID) (bool, error) {
	var enabled *bool
	err := s.DB.WithPrincipal(ctx, principal, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT telemetry_browser_signing_status($1, $2)", business, site).Scan(&enabled)
	})
	if err != nil {
		return false, mapErr(err)
	}
	if enabled == nil {
		return false, errs.ErrNotFound
	}
	return *enabled, nil
}

// SetBrowserSigning enables or rotates the dedicated forwarding credential when enable is true.
func (s *Service) SetBrowserSigning(ctx context.Context, principal, business, site uuid.UUID, enable bool) (string, error) {
	var plaintext string
	var sealed *string
	var version *uuid.UUID
	err := s.DB.WithPrincipal(ctx, principal, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM telemetry_client
			WHERE id = $1 AND business_id = $2 AND kind = 'analytics'
			  AND status = 'active' AND revoked_at IS NULL
			  AND business_id IN (
			      SELECT business_id FROM businesses_with_permission(current_principal(), 'telemetry.write')
			  )
		)`, site, business).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return errs.ErrNotFound
		}
		if enable {
			if s.Sealer == nil {
				return errBrowserSigningUnavailable
			}
			secret, err := newSecret()
			if err != nil {
				return err
			}
			ciphertext, err := s.Sealer.Seal([]byte(secret))
			if err != nil {
				return err
			}
			generation := uuid.New()
			plaintext, sealed, version = secret, &ciphertext, &generation
		}
		var changed bool
		if err := tx.QueryRow(ctx, "SELECT telemetry_set_browser_signing_secret($1, $2, $3, $4)",
			business, site, sealed, version).Scan(&changed); err != nil {
			return err
		}
		if !changed {
			return errs.ErrNotFound
		}
		return nil
	})
	if err != nil {
		return "", mapErr(err)
	}
	return plaintext, nil
}

func (h *Handler) browserSigningStatus(w http.ResponseWriter, r *http.Request) {
	principal, business, site, ok := moveRouteIDs(w, r)
	if !ok {
		return
	}
	enabled, err := h.Svc.browserSigningEnabled(r.Context(), principal, business, site)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, browserSigningStatus{Enabled: enabled})
}

func (h *Handler) browserSigningChange(w http.ResponseWriter, r *http.Request) {
	principal, business, site, ok := moveRouteIDs(w, r)
	if !ok {
		return
	}
	enable := r.Method == http.MethodPost
	secret, err := h.Svc.SetBrowserSigning(r.Context(), principal, business, site, enable)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	slog.InfoContext(r.Context(), "browser-linked analytics forwarding updated",
		"client_id", site, "enabled", enable, "request_id", httpx.RequestIDFromContext(r.Context()))
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, browserSigningStatus{Enabled: enable, Secret: secret})
}
