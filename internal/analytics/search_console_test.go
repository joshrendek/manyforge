package analytics

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/oauth2"

	mfcrypto "github.com/manyforge/manyforge/internal/platform/crypto"
)

func searchTestClient(t *testing.T, handler http.HandlerFunc) *SearchConsole {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	sealer, err := mfcrypto.NewSealer(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	g, err := NewSearchConsole("test-client", "test-secret", "https://manyforge.example", sealer)
	if err != nil {
		t.Fatal(err)
	}
	g.apiRoot = server.URL
	g.auth.Endpoint.TokenURL = server.URL + "/token"
	return g
}

func TestSearchConsoleNormalizationAndGrantBinding(t *testing.T) {
	for raw, want := range map[string]string{"usa": "US", "IND": "IN", "gbr": "GB", "DEU": "DE", "zzz": "", "001": "", "XXA": ""} {
		if got := searchCountry(raw); got != want {
			t.Errorf("searchCountry(%q) = %q; want %q", raw, got, want)
		}
	}
	for _, test := range []struct {
		raw, origin, prefix string
		ok                  bool
	}{
		{"sc-domain:example.com", "example.com", "", true},
		{"https://www.example.com/docs/", "https://www.example.com", "/docs/", true},
		{"http://www.example.com:80/", "http://www.example.com", "/", true},
		{"http://www.example.com:443/", "http://www.example.com:443", "/", true},
		{"https://user@example.com/", "", "", false},
		{"https://example.com/?secret=x", "", "", false},
		{"sc-domain:example.com/", "", "", false},
	} {
		p, ok := parseSearchProperty(test.raw)
		if ok != test.ok || p.Origin != test.origin || p.Prefix != test.prefix {
			t.Errorf("property %q: %+v %v", test.raw, p, ok)
		}
	}
	normalized, ok := searchBrandTerms([]string{" Ｓｙｓｗａｒｄ ", "SysWard", "SYSWARD cloud"})
	if !ok || strings.Join(normalized, ",") != "sysward,sysward cloud" {
		t.Fatalf("brand normalization: %q %v", normalized, ok)
	}
	if _, ok := searchBrandTerms([]string{"bad\u0001term"}); ok {
		t.Fatal("accepted a control character")
	}

	g := searchTestClient(t, func(http.ResponseWriter, *http.Request) {})
	scope := searchGrantScope{uuid.New(), uuid.New(), uuid.New(), uuid.New()}
	ref, err := g.seal(scope, "refresh", "synthetic-credential")
	if err != nil {
		t.Fatal(err)
	}
	r, err := g.unseal(scope, "refresh", ref)
	if err != nil || r != "synthetic-credential" {
		t.Fatalf("round trip: %v", err)
	}
	other := scope
	other.Root = uuid.New()
	if _, err := g.unseal(other, "refresh", ref); !errors.Is(err, errSearchGrant) {
		t.Fatalf("root binding: %v", err)
	}
	other = scope
	other.Site = uuid.New()
	if _, err := g.unseal(other, "refresh", ref); !errors.Is(err, errSearchGrant) {
		t.Fatalf("site binding: %v", err)
	}
	if _, err := g.unseal(scope, "verifier", ref); !errors.Is(err, errSearchGrant) {
		t.Fatalf("purpose binding: %v", err)
	}
}

func TestSearchConsoleGooglePaginationAndFinalizedDates(t *testing.T) {
	var offsets []int
	g := searchTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer access" {
			t.Error("missing Google access token")
		}
		if !strings.Contains(r.URL.EscapedPath(), url.PathEscape("https://example.com/")) {
			t.Error("property path not escaped")
		}
		var input googleSearchInput
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
		}
		if input.Type != "web" || input.DataState != "final" {
			t.Errorf("invalid web scope: %+v", input)
		}
		if input.Dimensions[0] == "date" {
			if input.EndDate != "2026-03-06" {
				t.Errorf("Pacific end day: %s", input.EndDate)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"rows": []googleSearchRow{
				{Keys: []string{"2026-03-05"}}, {Keys: []string{"2026-03-04"}}, {Keys: []string{"2026-03-06"}},
			}})
			return
		}
		offsets = append(offsets, input.StartRow)
		if strings.Join(input.Dimensions, ",") != "page,country,query" || input.StartDate != input.EndDate {
			t.Errorf("daily query: %+v", input)
		}
		row := googleSearchRow{Keys: []string{"https://example.com/docs/?sensitive=discard", "usa", " Agent patching "}, Clicks: 1, Impressions: 10, Position: 5}
		var rows []googleSearchRow
		for n := 0; n < input.RowLimit; n++ {
			rows = append(rows, row)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"rows": rows})
	})
	ctx := context.Background()
	now := time.Date(2026, 3, 8, 8, 15, 0, 0, time.UTC)
	day, err := g.latestDate(ctx, "access", "https://example.com/", now)
	if err != nil || day == nil || day.Format(time.DateOnly) != "2026-03-06" {
		t.Fatalf("discovery = %v %v", day, err)
	}
	rows, capped, err := g.dayRows(ctx, "access", "https://example.com/", *day, "query", 2, 3)
	if err != nil || !capped || len(rows) != 1 || len(offsets) != 2 || offsets[1] != 2 {
		t.Fatalf("paging: %v %v %v %v", rows, capped, err, offsets)
	}
	row := rows[0]
	if row.Country != "US" || row.Path != "/docs" || row.Query != "agent patching" || row.Clicks != 3 ||
		row.Impressions != 30 || row.PositionWeight != 150 {
		t.Fatalf("aggregation: %+v", row)
	}
}

func TestSearchConsoleOAuthRelayAndProviderFailures(t *testing.T) {
	state := oauth2.GenerateVerifier()
	router := chi.NewRouter()
	SearchConsoleCallbackRoutes(router)
	browser := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, searchConsoleCallback+"?"+url.Values{
		"state": {state}, "code": {"code with whitespace"}, "return_to": {"https://attacker.example"},
	}.Encode(), nil)
	router.ServeHTTP(browser, r)
	if browser.Code != http.StatusSeeOther || browser.Header().Get("Location") != "/analytics/search-console/callback" {
		t.Errorf("invalid provider response redirected unexpectedly: %d %q", browser.Code, browser.Header().Get("Location"))
	}
	browser = httptest.NewRecorder()
	r = httptest.NewRequest(http.MethodGet, searchConsoleCallback+"?"+url.Values{"state": {state}, "code": {"fake-provider-code"}}.Encode(), nil)
	router.ServeHTTP(browser, r)
	where, err := url.Parse(browser.Header().Get("Location"))
	if err != nil || where.Host != "" || where.RawQuery != "" ||
		!strings.Contains(where.Fragment, "fake-provider-code") || browser.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("callback relay: %v %v", where, err)
	}

	g := searchTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/token" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"raw secret marker"}`))
		} else {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"errors":[{"reason":"userRateLimitExceeded"}]}}`))
		}
	})
	if _, err := g.refresh(context.Background(), "refresh"); !errors.Is(err, errSearchGrant) || strings.Contains(err.Error(), "marker") {
		t.Fatalf("provider auth classification: %v", err)
	}
	if _, err := g.properties(context.Background(), "access"); !errors.Is(err, errSearchProvider) {
		t.Fatalf("provider quota classification: %v", err)
	}
}
