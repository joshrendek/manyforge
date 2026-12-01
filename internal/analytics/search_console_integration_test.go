//go:build integration

package analytics

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/manyforge/manyforge/internal/platform/db/testdb"
	"github.com/manyforge/manyforge/internal/platform/httpx"
)

type searchTestSite struct{ business, principal, site uuid.UUID }

func seedSearchSite(t *testing.T, db *testdb.TestDB) searchTestSite {
	t.Helper()
	s := searchTestSite{uuid.New(), uuid.New(), uuid.New()}
	account := uuid.New()
	ctx := context.Background()
	for _, st := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO account(id,email,display_name,status,email_verified_at)
		  VALUES($1,$2,'Search Fixture','active',now())`, []any{account, account.String() + "@search.test"}},
		{`INSERT INTO principal(id,kind,account_id) VALUES($1,'human',$2)`, []any{s.principal, account}},
		{`INSERT INTO business(id,parent_id,tenant_root_id,name,status)
		  VALUES($1,NULL,$1,'Search Fixture','active')`, []any{s.business}},
		{`INSERT INTO business_closure(ancestor_id,descendant_id,depth,tenant_root_id)
		  VALUES($1,$1,0,$1)`, []any{s.business}},
		{`INSERT INTO membership(principal_id,business_id,tenant_root_id,role_id)
		  SELECT $1,$2,$2,id FROM role WHERE tenant_root_id IS NULL AND key='owner'`, []any{s.principal, s.business}},
		{`INSERT INTO telemetry_client(id,business_id,tenant_root_id,kind,name,publishable_key)
		  VALUES($1,$2,$2,'analytics','Search Fixture',$3)`, []any{s.site, s.business, "mfk_" + strings.ReplaceAll(s.site.String(), "-", "")}},
	} {
		if _, err := db.Super.Exec(ctx, st.query, st.args...); err != nil {
			t.Fatalf("seed search site: %v", err)
		}
	}
	return s
}

func (s searchTestSite) route(site uuid.UUID) string {
	return "/businesses/" + s.business.String() + "/analytics/sites/" + site.String() + "/search-console"
}

func TestSearchConsoleLifecycleAndAttribution(t *testing.T) {
	ctx := context.Background()
	db, err := testdb.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close(ctx) })
	site := seedSearchSite(t, db)
	foreign := seedSearchSite(t, db)
	loTime := time.Now().In(searchPacific).AddDate(0, 0, -3)
	lo := time.Date(loTime.Year(), loTime.Month(), loTime.Day(), 0, 0, 0, 0, searchPacific)
	utcBase := lo.UTC().Truncate(24 * time.Hour)
	day := lo.Format(time.DateOnly)

	const property = "sc-domain:example.com"
	var exchangeCalls atomic.Int32
	var inaccessible atomic.Bool
	g := searchTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/token":
			if err := r.ParseForm(); err != nil {
				t.Error(err)
			}
			switch r.Form.Get("grant_type") {
			case "authorization_code":
				exchangeCalls.Add(1)
				if len(r.Form.Get("code_verifier")) != 43 || r.Form.Get("code") != "fixture-code" ||
					r.Form.Get("redirect_uri") != "https://manyforge.example"+searchConsoleCallback {
					t.Error("wrong authorization request")
				}
				fmt.Fprintf(w, `{"access_token":"test-access","refresh_token":"test-refresh","expires_in":3600,"token_type":"Bearer","scope":%q}`, searchConsoleScope)
			case "refresh_token":
				if r.Form.Get("refresh_token") != "test-refresh" {
					t.Error("missing stored test refresh token")
				}
				if inaccessible.Load() {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
					return
				}
				_, _ = w.Write([]byte(`{"access_token":"test-access","expires_in":3600,"token_type":"Bearer"}`))
			default:
				t.Error("wrong token grant")
				w.WriteHeader(http.StatusBadRequest)
			}
		case r.URL.Path == "/sites":
			_, _ = w.Write([]byte(`{"siteEntry":[{"siteUrl":"sc-domain:example.com","permissionLevel":"siteOwner"},
				{"siteUrl":"sc-domain:unverified.example","permissionLevel":"siteUnverifiedUser"}]}`))
		case strings.HasSuffix(r.URL.Path, "/searchAnalytics/query"):
			if r.Header.Get("Authorization") != "Bearer test-access" || !strings.Contains(r.URL.Path, property) {
				t.Error("query did not use the active property's grant")
			}
			var input googleSearchInput
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Error(err)
			}
			var rows []googleSearchRow
			switch len(input.Dimensions) {
			case 1:
				rows = []googleSearchRow{{Keys: []string{day}}}
			case 2:
				rows = []googleSearchRow{
					{Keys: []string{"https://example.com/landing/?campaign=strip", "usa"}, Clicks: 36, Impressions: 9200, Position: 3.5},
					{Keys: []string{"https://app.example.com/landing", "ind"}, Clicks: 45, Impressions: 3000, Position: 7},
				}
			case 3:
				rows = []googleSearchRow{
					{Keys: []string{"https://example.com/landing", "usa", "SysWard"}, Clicks: 34, Impressions: 9000, Position: 1},
					{Keys: []string{"https://example.com/landing", "usa", "linux patch management"}, Clicks: 2, Impressions: 200, Position: 10},
					{Keys: []string{"https://app.example.com/landing", "ind", "patching agents"}, Clicks: 4, Impressions: 750, Position: 14},
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"rows": rows})
		default:
			http.NotFound(w, r)
		}
	})

	handler := NewHandler(NewService(db.App))
	handler.Search = g
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, err := uuid.Parse(r.Header.Get("X-Test-Principal"))
			if err != nil {
				t.Error(err)
			}
			next.ServeHTTP(w, r.WithContext(httpx.WithPrincipal(r.Context(), id)))
		})
	})
	handler.ReadRoutes(router)
	handler.WriteRoutes(router)
	handler.SearchConsoleCompletionRoutes(router)
	call := func(method, path, input string, principal uuid.UUID) *httptest.ResponseRecorder {
		t.Helper()
		res := httptest.NewRecorder()
		r := httptest.NewRequest(method, path, strings.NewReader(input))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Test-Principal", principal.String())
		router.ServeHTTP(res, r)
		return res
	}
	expect := func(method, path, input string, principal uuid.UUID, code int) *httptest.ResponseRecorder {
		t.Helper()
		res := call(method, path, input, principal)
		if res.Code != code {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, res.Code, code, res.Body.String())
		}
		return res
	}
	route := site.route(site.site)
	start := expect(http.MethodPost, route+"/authorize", "{}", site.principal, 200)
	var started struct {
		URL string `json:"authorization_url"`
	}
	if err := json.Unmarshal(start.Body.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	authURL, err := url.Parse(started.URL)
	if err != nil {
		t.Fatal(err)
	}
	params := authURL.Query()
	if params.Get("scope") != searchConsoleScope || params.Get("code_challenge_method") != "S256" || params.Get("access_type") != "offline" {
		t.Fatalf("OAuth authorization: %v", params)
	}
	body := fmt.Sprintf(`{"state":%q,"code":"fixture-code"}`, params.Get("state"))
	const complete = "/analytics/search-console/complete"
	expect(http.MethodPost, complete, body, foreign.principal, 404)
	expect(http.MethodPost, complete, body, site.principal, 200)
	expect(http.MethodPost, complete, body, site.principal, 404)
	if exchangeCalls.Load() != 1 {
		t.Fatalf("token exchanges = %d", exchangeCalls.Load())
	}
	properties := expect(http.MethodGet, route+"/properties", "", site.principal, 200)
	if !strings.Contains(properties.Body.String(), property) || strings.Contains(properties.Body.String(), "unverified") ||
		strings.Contains(properties.Body.String(), "test-refresh") {
		t.Fatalf("properties: %s", properties.Body.String())
	}
	expect(http.MethodPut, route+"/property", `{"property":"sc-domain:unverified.example"}`, site.principal, 404)
	expect(http.MethodPut, route+"/property", fmt.Sprintf(`{"property":%q}`, property), site.principal, 204)
	expect(http.MethodPatch, route, `{"brand_terms":["  SYSWARD  "],"min_impressions":100}`, site.principal, 204)

	target := uuid.New()
	for _, m := range []struct{ method, suffix, body string }{
		{"GET", "", ""}, {"POST", "/authorize", "{}"}, {"GET", "/properties", ""},
		{"PUT", "/property", `{"property":"sc-domain:example.com"}`},
		{"PATCH", "", `{"brand_terms":["x"],"min_impressions":100}`}, {"DELETE", "", ""},
	} {
		a := expect(m.method, site.route(foreign.site)+m.suffix, m.body, site.principal, 404)
		b := expect(m.method, site.route(target)+m.suffix, m.body, site.principal, 404)
		if a.Body.String() != b.Body.String() {
			t.Errorf("%s %s exposes foreign site", m.method, m.suffix)
		}
	}

	var rootRef string
	if err := db.Super.QueryRow(ctx, "SELECT refresh_ref FROM analytics_search_connection WHERE client_id=$1", site.site).Scan(&rootRef); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rootRef, "test-refresh") {
		t.Fatal("plaintext refresh credential at rest")
	}

	// Browser-origin projection covers both UTC dates inside the selected Pacific day.
	for n := 0; n < 2; n++ {
		from := utcBase.AddDate(0, 0, n)
		partition := fmt.Sprintf("CREATE TABLE search_event_fixture_%d PARTITION OF analytics_event FOR VALUES FROM ('%s') TO ('%s')",
			n, from.Format(time.RFC3339), from.AddDate(0, 0, 1).Format(time.RFC3339))
		if _, err := db.Super.Exec(ctx, partition); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Super.Exec(ctx, `UPDATE rollup_state SET watermark_ingested_at=$1
        WHERE rollup_name='analytics_search_origin_coverage'`, lo.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	signup, install, funnel := uuid.New(), uuid.New(), uuid.New()
	for _, goal := range []struct {
		id      uuid.UUID
		matcher string
	}{{signup, "signup_created"}, {install, "installed"}} {
		if _, err := db.Super.Exec(ctx, `INSERT INTO analytics_goal(id,tenant_root_id,business_id,client_id,name,kind,matcher,enabled_at)
		      VALUES($1,$2,$2,$3,$4,'event',$4,$5)`, goal.id, site.business, site.site, goal.matcher, lo.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Super.Exec(ctx, `INSERT INTO analytics_funnel(id,tenant_root_id,business_id,client_id,first_goal_id,second_goal_id,enabled_at)
	      VALUES($1,$2,$2,$3,$4,$5,$6)`, funnel, site.business, site.site, signup, install, lo.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	nextUTC := utcBase.AddDate(0, 0, 1)
	addEvent := func(at time.Time, visitor, name, path, origin, country, ref string) {
		t.Helper()
		source, channel := "linked", ""
		if name == "pageview" {
			source, channel = "browser", "organic_search"
		}
		if _, err := db.Super.Exec(ctx, `INSERT INTO analytics_event(tenant_root_id,business_id,client_id,ingested_at,occurred_at,name,
            visitor_hash,path,browser_origin,country,referrer_host,acquisition_source,acquisition_channel)
          VALUES($1,$1,$2,$3,$3,$4,substring(sha256(convert_to($5,'UTF8')) FROM 1 FOR 16),
                 nullif($6,''),nullif($7,''),nullif($8,''),nullif($9,''),$10,nullif($11,''))`,
			site.business, site.site, at, name, visitor, path, origin, country, ref, source, channel); err != nil {
			t.Fatal(err)
		}
	}
	addEvent(lo.Add(-time.Minute), "earlier", "pageview", "/pre", "https://example.com", "US", "google.com")
	addEvent(lo.Add(time.Minute), "earlier", "pageview", "/landing", "https://example.com", "US", "google.com")
	addEvent(lo.Add(2*time.Minute), "shared", "pageview", "/landing", "https://example.com", "US", "www.google.com")
	addEvent(lo.Add(3*time.Minute), "shared", "signup_created", "", "", "", "")
	addEvent(lo.Add(4*time.Minute), "shared", "signup_created", "", "", "", "")
	addEvent(lo.Add(5*time.Minute), "shared", "installed", "", "", "", "")
	addEvent(nextUTC.Add(time.Minute), "shared", "pageview", "/landing", "https://app.example.com", "IN", "www.google.co.in")
	addEvent(nextUTC.Add(2*time.Minute), "shared", "installed", "", "", "", "")
	addEvent(nextUTC.Add(3*time.Minute), "shared", "signup_created", "", "", "", "")
	addEvent(nextUTC.Add(4*time.Minute), "unknown", "pageview", "/landing", "", "US", "google.com")
	addEvent(nextUTC.Add(5*time.Minute), "bing", "pageview", "/landing", "https://example.com", "US", "bing.com")

	if worked, err := g.syncNext(ctx, db.App); err != nil || !worked {
		t.Fatalf("import = %v %v", worked, err)
	}
	type result struct {
		Status   string `json:"status"`
		Coverage struct {
			Last        string
			Imported    int `json:"imported_days"`
			Traffic     int `json:"traffic_days"`
			Conversions int `json:"conversion_days"`
			Unmapped    int `json:"unmapped_visits"`
		}
		Pages []struct {
			Origin, Country                          string
			Impressions, Clicks, Visits, Conversions int
		}
		QueryBrands []struct {
			Brand       string
			Impressions int
		} `json:"query_brands"`
		Opportunities []struct {
			Query    string
			Position float64
		}
	}
	getReport := func(query string) result {
		t.Helper()
		res := expect(http.MethodGet, route+query, "", site.principal, 200)
		var r result
		if err := json.Unmarshal(res.Body.Bytes(), &r); err != nil {
			t.Fatalf("decode report: %v", err)
		}
		return r
	}
	show := getReport("?days=7&goal_id=" + funnel.String())
	if show.Coverage.Last != day || show.Coverage.Imported != 1 || show.Coverage.Traffic != 1 || show.Coverage.Conversions != 1 ||
		show.Coverage.Unmapped != 1 || len(show.Pages) != 2 || show.Pages[0].Origin != "https://example.com" ||
		show.Pages[0].Visits != 1 || show.Pages[0].Conversions != 1 || show.Pages[0].Impressions != 9200 ||
		show.Pages[1].Visits != 1 || show.Pages[1].Conversions != 0 || show.Pages[1].Clicks != 45 {
		t.Fatalf("Pacific same-day funnel: %+v", show)
	}
	show = getReport("?days=7&country=US&landing_path=%2Flanding&brand=non_brand&goal_id=" + signup.String())
	if len(show.Pages) != 1 || show.Pages[0].Visits != 1 || show.Pages[0].Conversions != 1 ||
		len(show.QueryBrands) != 2 || show.QueryBrands[0].Impressions != 9000 ||
		len(show.Opportunities) != 1 || show.Opportunities[0].Query != "linux patch management" || show.Opportunities[0].Position != 10 {
		t.Fatalf("country and brand: %+v", show)
	}

	// Tenant cutover preserves row counts for its reconciliation check. A root
	// rewrite must erase the credential and deny direct report-table reads.
	move, err := db.Super.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := move.Exec(ctx, "SET CONSTRAINTS ALL DEFERRED"); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"analytics_search_connection", "analytics_search_day", "analytics_search_row"} {
		if _, err := move.Exec(ctx, "UPDATE "+table+" SET tenant_root_id=$1 WHERE client_id=$2", foreign.business, site.site); err != nil {
			t.Fatal(err)
		}
	}
	if err := move.QueryRow(ctx, "SELECT refresh_ref FROM analytics_search_connection WHERE client_id=$1", site.site).Scan(&rootRef); err != nil || rootRef != "" {
		t.Fatalf("moving root retained credentials: %v", err)
	}
	if _, err := move.Exec(ctx, "SET LOCAL ROLE manyforge_app"); err != nil {
		t.Fatal(err)
	}
	if _, err := move.Exec(ctx, "SELECT set_config('manyforge.principal_id',$1,true)", site.principal.String()); err != nil {
		t.Fatal(err)
	}
	var visible int
	if err := move.QueryRow(ctx, "SELECT count(*) FROM analytics_search_row WHERE client_id=$1", site.site).Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("moved authorization exposed rows: %d %v", visible, err)
	}
	if err := move.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	// Repeating a day replaces its entire snapshot. A failed token refresh
	// preserves it, and a disconnect invalidates any already-obtained lease.
	if _, err := db.Super.Exec(ctx, `UPDATE analytics_search_connection SET next_sync_at=now() WHERE client_id=$1`, site.site); err != nil {
		t.Fatal(err)
	}
	var lease uuid.UUID
	if err := db.App.Pool().QueryRow(ctx, `SELECT lease_id FROM analytics_search_claim()`).Scan(&lease); err != nil {
		t.Fatal(err)
	}
	payload := `[{"kind":"page","origin":"https://example.com","path":"/landing","country":"US","query":"","clicks":36,"impressions":9200,"position_weight":32200}]`
	var done bool
	if err := db.App.Pool().QueryRow(ctx, `SELECT analytics_search_finish($1,$2,false,false,$3,$4)`,
		lease, day, payload, googleSearchHosts).Scan(&done); err != nil || !done {
		t.Fatalf("repeat import: %v %v", done, err)
	}
	show = getReport("?days=7&goal_id=" + funnel.String())
	if len(show.Pages) != 2 || show.Pages[0].Impressions != 9200 || len(show.QueryBrands) != 0 {
		t.Fatalf("replacement did not clear previous query rows: %+v", show)
	}
	if _, err := db.Super.Exec(ctx, `UPDATE analytics_search_connection SET next_sync_at=now() WHERE client_id=$1`, site.site); err != nil {
		t.Fatal(err)
	}
	inaccessible.Store(true)
	if worked, err := g.syncNext(ctx, db.App); err == nil || !worked {
		t.Fatalf("revoked grant: %v %v", worked, err)
	}
	if show = getReport("?days=7"); show.Status != "reauthorize" || show.Coverage.Imported != 1 {
		t.Fatalf("revocation should preserve previously imported data: %+v", show)
	}
	if _, err := db.Super.Exec(ctx, `UPDATE analytics_search_connection SET status='active',next_sync_at=now() WHERE client_id=$1`, site.site); err != nil {
		t.Fatal(err)
	}
	if err := db.App.Pool().QueryRow(ctx, `SELECT lease_id FROM analytics_search_claim()`).Scan(&lease); err != nil {
		t.Fatal(err)
	}
	expect(http.MethodDelete, route, "", site.principal, 204)
	if err := db.App.Pool().QueryRow(ctx, `SELECT analytics_search_finish($1,$2,false,false,$3,$4)`,
		lease, day, payload, googleSearchHosts).Scan(&done); err != nil || done {
		t.Fatalf("stale lease persisted: %v %v", done, err)
	}
	if show = getReport("?days=7"); show.Status != "disconnected" || show.Coverage.Imported != 0 {
		t.Fatalf("disconnect left data: %+v", show)
	}
}
