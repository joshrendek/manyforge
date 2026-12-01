package analytics

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"

	"github.com/manyforge/manyforge/internal/platform/errs"
	"github.com/manyforge/manyforge/internal/platform/httpx"
)

const searchSiteRoute = "/businesses/{id}/analytics/sites/{clientID}/search-console"

type searchGrantScope struct {
	Root, Business, Site, Attempt uuid.UUID
}

func (s searchGrantScope) binding(purpose string) []byte {
	return []byte("search-console/" + purpose + "/" + s.Root.String() + "/" +
		s.Business.String() + "/" + s.Site.String() + "/" + s.Attempt.String())
}

func (g *SearchConsole) seal(s searchGrantScope, purpose, raw string) (string, error) {
	return g.sealer.SealWithContext([]byte(raw), s.binding(purpose))
}

func (g *SearchConsole) unseal(s searchGrantScope, purpose, ref string) (string, error) {
	raw, err := g.sealer.OpenWithContext(ref, s.binding(purpose))
	if err != nil {
		return "", errSearchGrant
	}
	return string(raw), nil
}

func validSearchState(state string) bool {
	if len(state) != 43 {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(state)
	return err == nil && len(raw) == 32
}

func validSearchCode(code string) bool {
	return code != "" && len(code) <= 2048 && strings.IndexFunc(code, func(r rune) bool {
		return r < 0x21 || r > 0x7e
	}) < 0
}

// SearchConsoleCallbackRoutes mounts the public Google authorization redirect. The
// code moves into a fragment before the SPA loads, and the authenticated SPA
// exchanges it using a JSON body. No credential is bound by this public relay.
func SearchConsoleCallbackRoutes(r chi.Router) {
	r.Get(searchConsoleCallback, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		dest := "/analytics/search-console/callback"
		query := r.URL.Query()
		state, code := query.Get("state"), query.Get("code")
		if validSearchState(state) && validSearchCode(code) && query.Get("error") == "" {
			dest += "#" + url.Values{"state": {state}, "code": {code}}.Encode()
		}
		http.Redirect(w, r, dest, http.StatusSeeOther)
	})
}

func (h *Handler) SearchConsoleCompletionRoutes(r chi.Router) {
	// The single-use state resolves its own business/site. The database checks
	// the current principal and telemetry.write before accepting the callback.
	r.Post("/analytics/search-console/complete", h.searchComplete)
}

func (h *Handler) searchStart(w http.ResponseWriter, r *http.Request) {
	principal, business, site, ok := propertyRuleRouteIDs(w, r)
	if !ok {
		return
	}
	state := oauth2.GenerateVerifier()
	verifier := oauth2.GenerateVerifier()
	hash := sha256.Sum256([]byte(state))
	scope := searchGrantScope{Business: business, Site: site, Attempt: uuid.New()}
	err := h.Svc.DB.WithPrincipal(r.Context(), principal, func(tx pgx.Tx) error {
		var root *uuid.UUID
		if err := tx.QueryRow(r.Context(), "SELECT analytics_search_scope($1,$2)", business, site).Scan(&root); err != nil {
			return err
		}
		if root == nil {
			return errs.ErrNotFound
		}
		if h.Search == nil {
			return errSearchDisabled
		}
		scope.Root = *root
		ref, err := h.Search.seal(scope, "verifier", verifier)
		if err != nil {
			return err
		}
		return searchMutation(r.Context(), tx, "SELECT analytics_search_start($1,$2,$3,$4,$5)",
			business, site, scope.Attempt, hash[:], ref)
	})
	if err != nil {
		writeSearchError(w, r, err)
		return
	}
	location := h.Search.auth.AuthCodeURL(state, oauth2.AccessTypeOffline, oauth2.S256ChallengeOption(verifier),
		oauth2.SetAuthURLParam("prompt", "consent"))
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, map[string]string{"authorization_url": location})
}

var errSearchDisabled = errors.New("search console integration is not configured")

func writeSearchError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, errSearchDisabled):
		httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "search_console_disabled"})
	case errors.Is(err, errSearchGrant):
		httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "search_console_reauthorize"})
	case errors.Is(err, errSearchProvider):
		httpx.WriteError(w, r, errs.ErrUpstream)
	default:
		httpx.WriteError(w, r, mapErr(err))
	}
}

func searchMutation(ctx context.Context, tx pgx.Tx, query string, args ...any) error {
	var ok bool
	if err := tx.QueryRow(ctx, query, args...).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return errs.ErrNotFound
	}
	return nil
}

func (h *Handler) searchComplete(w http.ResponseWriter, r *http.Request) {
	principal, ok := httpx.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	var input struct {
		State string `json:"state"`
		Code  string `json:"code"`
	}
	if !httpx.DecodeJSONLimit(w, r, &input, 4<<10) {
		return
	}
	if !validSearchState(input.State) || !validSearchCode(input.Code) {
		writeSearchError(w, r, errs.ErrNotFound)
		return
	}
	if h.Search == nil {
		writeSearchError(w, r, errSearchDisabled)
		return
	}
	hash := sha256.Sum256([]byte(input.State))
	var scope searchGrantScope
	var verifierRef string
	err := h.Svc.DB.WithPrincipal(r.Context(), principal, func(tx pgx.Tx) error {
		return tx.QueryRow(r.Context(), "SELECT * FROM analytics_search_consume($1)", hash[:]).
			Scan(&scope.Business, &scope.Site, &scope.Root, &scope.Attempt, &verifierRef)
	})
	if err != nil {
		writeSearchError(w, r, err)
		return
	}
	verifier, err := h.Search.unseal(scope, "verifier", verifierRef)
	if err != nil {
		writeSearchError(w, r, err)
		return
	}
	token, err := h.Search.exchange(r.Context(), input.Code, verifier)
	if err != nil {
		writeSearchError(w, r, err)
		return
	}
	ref, err := h.Search.seal(scope, "refresh", token.RefreshToken)
	if err != nil {
		writeSearchError(w, r, err)
		return
	}
	err = h.Svc.DB.WithPrincipal(r.Context(), principal, func(tx pgx.Tx) error {
		return searchMutation(r.Context(), tx, "SELECT analytics_search_save_candidate($1,$2,$3,$4)",
			scope.Business, scope.Site, scope.Attempt, ref)
	})
	if err != nil {
		writeSearchError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]uuid.UUID{"business_id": scope.Business, "site_id": scope.Site})
}

func (h *Handler) searchCandidate(ctx context.Context, principal, business, site uuid.UUID) (
	searchGrantScope, *oauth2.Token, []searchProperty, error,
) {
	scope := searchGrantScope{Business: business, Site: site}
	var ref string
	err := h.Svc.DB.WithPrincipal(ctx, principal, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT * FROM analytics_search_candidate($1,$2)", business, site).
			Scan(&scope.Root, &scope.Attempt, &ref)
	})
	if err != nil {
		return scope, nil, nil, err
	}
	if h.Search == nil {
		return scope, nil, nil, errSearchDisabled
	}
	refresh, err := h.Search.unseal(scope, "refresh", ref)
	if err != nil {
		return scope, nil, nil, err
	}
	token, err := h.Search.refresh(ctx, refresh)
	if err != nil {
		return scope, nil, nil, err
	}
	properties, err := h.Search.properties(ctx, token.AccessToken)
	return scope, token, properties, err
}

func (h *Handler) searchProperties(w http.ResponseWriter, r *http.Request) {
	principal, business, site, ok := propertyRuleRouteIDs(w, r)
	if !ok {
		return
	}
	_, _, properties, err := h.searchCandidate(r.Context(), principal, business, site)
	if err != nil {
		writeSearchError(w, r, err)
		return
	}
	sort.Slice(properties, func(i, j int) bool { return properties[i].Value < properties[j].Value })
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, map[string][]searchProperty{"properties": properties})
}

func (h *Handler) searchActivate(w http.ResponseWriter, r *http.Request) {
	principal, business, site, ok := propertyRuleRouteIDs(w, r)
	if !ok {
		return
	}
	var input struct {
		Property string `json:"property"`
	}
	if !httpx.DecodeJSONLimit(w, r, &input, 4<<10) {
		return
	}
	scope, token, properties, err := h.searchCandidate(r.Context(), principal, business, site)
	if err != nil {
		writeSearchError(w, r, err)
		return
	}
	var selected searchProperty
	for _, property := range properties {
		if property.Value == input.Property {
			selected = property
			break
		}
	}
	if selected.Value == "" {
		writeSearchError(w, r, errs.ErrNotFound)
		return
	}
	ref, err := h.Search.seal(scope, "refresh", token.RefreshToken)
	if err != nil {
		writeSearchError(w, r, err)
		return
	}
	err = h.Svc.DB.WithPrincipal(r.Context(), principal, func(tx pgx.Tx) error {
		return searchMutation(r.Context(), tx, "SELECT analytics_search_activate($1,$2,$3,$4,$5,$6,$7)",
			business, site, scope.Attempt, selected.Value, selected.Origin, selected.Prefix, ref)
	})
	if err != nil {
		writeSearchError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) searchDisconnect(w http.ResponseWriter, r *http.Request) {
	principal, business, site, ok := propertyRuleRouteIDs(w, r)
	if !ok {
		return
	}
	err := h.Svc.DB.WithPrincipal(r.Context(), principal, func(tx pgx.Tx) error {
		return searchMutation(r.Context(), tx, "SELECT analytics_search_disconnect($1,$2)", business, site)
	})
	if err != nil {
		writeSearchError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
