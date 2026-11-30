//go:build integration

package analytics_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/manyforge/manyforge/internal/analytics"
	"github.com/manyforge/manyforge/internal/telemetry"
)

type goalResponse struct {
	ID         uuid.UUID  `json:"id"`
	Name       string     `json:"name"`
	Kind       string     `json:"kind"`
	Matcher    string     `json:"matcher"`
	EnabledAt  time.Time  `json:"enabled_at"`
	ArchivedAt *time.Time `json:"archived_at"`
}

type conversionResult struct {
	Visits      int      `json:"visits"`
	StepOne     int      `json:"step_one"`
	Converted   int      `json:"converted"`
	GoalEvents  int      `json:"goal_events"`
	Unmatched   int      `json:"unmatched_events"`
	Rate        *float64 `json:"rate"`
	StepTwoRate *float64 `json:"step_two_rate"`
	Series      []struct {
		Date      string `json:"date"`
		Converted int    `json:"converted"`
	} `json:"series"`
	Comparison struct {
		Complete bool `json:"complete"`
	} `json:"comparison"`
}

func (e *env) goalsRequest(t *testing.T, method string, site uuid.UUID, suffix, body string) (int, string) {
	t.Helper()
	return e.analyticsRequest(t, method, "/sites/"+site.String()+suffix, body)
}

func (e *env) analyticsRequest(t *testing.T, method, path, body string) (int, string) {
	t.Helper()
	target := e.srv.URL + "/businesses/" + e.biz.String() + "/analytics" + path
	req, err := http.NewRequest(method, target, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	return sendAnalyticsRequest(t, req)
}

func (e *env) createTestGoal(t *testing.T, name, kind, matcher string) goalResponse {
	t.Helper()
	payload, _ := json.Marshal(map[string]string{"name": name, "kind": kind, "matcher": matcher})
	code, body := e.goalsRequest(t, http.MethodPost, e.site, "/goals", string(payload))
	if code != 201 {
		t.Fatalf("create goal: %d %s", code, body)
	}
	var g goalResponse
	if err := json.Unmarshal([]byte(body), &g); err != nil || g.ID == uuid.Nil {
		t.Fatalf("decode goal: %s %v", body, err)
	}
	return g
}

func (e *env) conversions(t *testing.T, suffix string) conversionResult {
	t.Helper()
	code, body := e.goalsRequest(t, http.MethodGet, e.site, "/conversions?days=7&"+suffix, "")
	if code != 200 {
		t.Fatalf("conversion report: %d %s", code, body)
	}
	var report conversionResult
	if err := json.Unmarshal([]byte(body), &report); err != nil {
		t.Fatalf("decode conversion report: %s %v", body, err)
	}
	return report
}

func TestGoalRatesAndDrilldownUseTheSameEligibleCohort(t *testing.T) {
	ctx, e := newEnv(t)
	day := timeNow().AddDate(0, 0, -1)
	base := day.Add(12 * time.Hour)
	e.collectAcquisitionBucket(t, ctx, day)
	start := base.Add(-time.Minute)
	if _, err := e.tdb.Super.Exec(ctx, fmt.Sprintf(
		"CREATE TABLE analytics_event_goal_previous PARTITION OF analytics_event FOR VALUES FROM ('%s') TO ('%s')",
		day.Format(time.RFC3339), day.AddDate(0, 0, 1).Format(time.RFC3339))); err != nil {
		t.Fatal(err)
	}
	if _, err := e.tdb.Super.Exec(ctx, `UPDATE rollup_state SET watermark_ingested_at=$1
		WHERE rollup_name IN ('analytics_segments','analytics_acquisition')`, start); err != nil {
		t.Fatal(err)
	}

	signup := e.createTestGoal(t, "Signed up", "event", "signup_created")
	install := e.createTestGoal(t, "Installed", "event", "first_agent_install")
	pricing := e.createTestGoal(t, "Viewed pricing", "pageview", "/pricing")
	code, body := e.goalsRequest(t, http.MethodPut, e.site, "/funnel",
		fmt.Sprintf(`{"first_goal_id":%q,"second_goal_id":%q}`, signup.ID, install.ID))
	if code != 204 {
		t.Fatalf("set funnel: %d %s", code, body)
	}
	for _, table := range []string{"analytics_goal", "analytics_funnel"} {
		if _, err := e.tdb.Super.Exec(ctx, "UPDATE "+table+" SET enabled_at=$1", base); err != nil {
			t.Fatal(err)
		}
	}
	svc := analytics.NewService(e.tdb.App)
	if _, err := svc.ReplacePropertyRules(ctx, e.prin, e.biz, e.site, []analytics.PropertyRuleInput{{
		EventName: "signup_created", PropertyKey: "plan", Label: "Selected plan",
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.tdb.Super.Exec(ctx, "UPDATE analytics_property_rule SET enabled_at=$1", base); err != nil {
		t.Fatal(err)
	}

	type fixture struct {
		who, seconds                      int
		name, path, ref, country, channel string
		bot                               bool
	}
	for _, v := range []fixture{
		{1, 1, "pageview", "/docs", "google.com", "US", "organic_search", false},
		{1, 2, "first_agent_install", "", "", "", "", false},
		{1, 3, "signup_created", "", "", "", "", false},
		{1, 4, "signup_created", "", "", "", "", false},
		{1, 5, "first_agent_install", "", "", "", "", false},
		{1, 6, "pageview", "/pricing", "", "IN", "direct", false},
		{1, 7, "pageview", "/pricing", "", "IN", "direct", false},
		{2, 2, "pageview", "/alt", "google.com", "US", "organic_search", false},
		{2, 3, "first_agent_install", "", "", "", "", false},
		{2, 4, "signup_created", "", "", "", "", false},
		{3, 1, "pageview", "/docs", "chatgpt.com", "IN", "ai_assistant", false},
		{3, 2, "signup_created", "", "", "", "", false},
		{3, 3, "pageview", "/pricing", "", "US", "direct", false},
		{4, 1, "pageview", "/", "", "", "direct", false},
		{5, 5, "signup_created", "", "", "", "", false},
		{6, 1, "pageview", "/docs", "google.com", "US", "organic_search", true},
		{6, 4, "signup_created", "", "", "", "", true},
		{7, -10, "pageview", "/early", "google.com", "US", "organic_search", false},
		{7, 3, "signup_created", "", "", "", "", false},
	} {
		source := "linked"
		if v.name == "pageview" {
			source = "browser"
		}
		at := base.Add(time.Duration(v.seconds) * time.Second)
		if _, err := e.tdb.Super.Exec(ctx, `INSERT INTO analytics_event
			(tenant_root_id,business_id,client_id,occurred_at,ingested_at,visitor_hash,name,path,
			 referrer_host,country,acquisition_channel,acquisition_source,is_bot,props)
			VALUES ($1,$1,$2,$3,$3,$4,$5,nullif($6,''),nullif($7,''),nullif($8,''),nullif($9,''),$10,$11,
			        CASE WHEN $5='signup_created' THEN '{"plan":"starter"}'::jsonb ELSE '{}'::jsonb END)`,
			e.biz, e.site, at, bytes.Repeat([]byte{byte(v.who)}, 16), v.name, v.path, v.ref, v.country, v.channel, source, v.bot); err != nil {
			t.Fatal(err)
		}
	}
	e.rollup(t, ctx)
	report := e.conversions(t, "goal_id="+signup.ID.String())
	if report.Visits != 4 || report.Converted != 3 || report.GoalEvents != 4 || report.Unmatched != 1 ||
		report.Rate == nil || *report.Rate != 75 || report.Comparison.Complete ||
		len(report.Series) != 1 || report.Series[0].Date != day.Format(time.DateOnly) {
		t.Fatalf("signup report: %+v", report)
	}
	ordered := e.conversions(t, "funnel=true")
	if ordered.Visits != 4 || ordered.StepOne != 3 || ordered.Converted != 1 || ordered.StepTwoRate == nil ||
		*ordered.StepTwoRate < 33 || *ordered.StepTwoRate > 34 {
		t.Fatalf("ordered funnel: %+v", ordered)
	}
	pathGoal := e.conversions(t, "goal_id="+pricing.ID.String())
	if pathGoal.Visits != 4 || pathGoal.Converted != 2 || pathGoal.GoalEvents != 3 {
		t.Fatalf("page goal: %+v", pathGoal)
	}
	filters := "country=US&channel=organic_search&landing_path=%2Fdocs"
	unknown := e.conversions(t, "goal_id="+signup.ID.String()+"&country=unknown")
	if unknown.Visits != 1 || unknown.Converted != 0 || unknown.Unmatched != 0 {
		t.Fatalf("unknown country must use only visits with a landing: %+v", unknown)
	}

	filtered := e.conversions(t, "goal_id="+signup.ID.String()+"&"+filters)
	if filtered.Visits != 1 || filtered.Converted != 1 || filtered.GoalEvents != 2 || filtered.Unmatched != 0 ||
		filtered.Rate == nil || *filtered.Rate != 100 {
		t.Fatalf("filtered conversion report: %+v", filtered)
	}
	code, body = e.analyticsRequest(t, http.MethodGet, "/summary?client_id="+e.site.String()+"&days=7&"+filters, "")
	var summary analytics.Summary
	if code != 200 || json.Unmarshal([]byte(body), &summary) != nil || summary.Pageviews != 3 || summary.Visitors != 1 ||
		len(summary.TopPages) != 2 || summary.TopPages[0].Path != "/pricing" || summary.TopPages[0].Visitors != 1 ||
		len(summary.PropertyBreakdowns) != 1 || len(summary.PropertyBreakdowns[0].Values) != 1 ||
		summary.PropertyBreakdowns[0].Values[0].Events != 2 {
		t.Fatalf("filtered summary: %d %s", code, body)
	}
	code, body = e.goalsRequest(t, http.MethodGet, e.site, "/pages-by-country?days=7&"+filters, "")
	var pages struct {
		Rows []struct {
			Country, Path string
			Pageviews     int `json:"pageviews"`
		}
	}
	if code != 200 || json.Unmarshal([]byte(body), &pages) != nil || len(pages.Rows) != 2 ||
		pages.Rows[0].Path != "/pricing" || pages.Rows[0].Country != "US" || pages.Rows[0].Pageviews != 2 {
		t.Fatalf("page by entry country: %d %s", code, body)
	}
	code, body = e.goalsRequest(t, http.MethodGet, e.site, "/acquisition?days=7&event_name=signup_created&"+filters, "")
	var acquisition analytics.AcquisitionReport
	if code != 200 || json.Unmarshal([]byte(body), &acquisition) != nil || acquisition.Visits != 1 || acquisition.MatchedVisits != 1 ||
		acquisition.MatchedEvents != 2 || len(acquisition.Channels) != 1 {
		t.Fatalf("filtered acquisition: %d %s", code, body)
	}
	e.rollup(t, ctx)
	if repeat := e.conversions(t, "goal_id="+signup.ID.String()); repeat.Visits != report.Visits || repeat.GoalEvents != report.GoalEvents {
		t.Fatalf("replayed rollup changed totals: %+v", repeat)
	}
	archive := base.Add(6500 * time.Millisecond)
	if _, err := e.tdb.Super.Exec(ctx, "UPDATE analytics_goal SET archived_at=$1 WHERE id=$2", archive, pricing.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.tdb.Super.Exec(ctx, "UPDATE rollup_state SET watermark_ingested_at=$1 WHERE rollup_name='analytics_segments'", start); err != nil {
		t.Fatal(err)
	}
	e.rollup(t, ctx)
	if archived := e.conversions(t, "goal_id="+pricing.ID.String()); archived.Visits != 4 ||
		archived.Converted != 2 || archived.GoalEvents != 2 {
		t.Fatalf("archived goal kept a hit after the archival cutoff: %+v", archived)
	}

}

func TestGoalAndDrilldownEndpointsEnforceSiteOwnership(t *testing.T) {
	ctx, e := newEnv(t)
	a := e.createTestGoal(t, "Signup", "event", "signup")
	b := e.createTestGoal(t, "Pricing", "pageview", "/pricing")
	code, body := e.goalsRequest(t, http.MethodPatch, e.site, "/goals/"+a.ID.String(), `{"name":"Completed signup"}`)
	var edited goalResponse
	if code != 200 || json.Unmarshal([]byte(body), &edited) != nil || edited.Name != "Completed signup" ||
		edited.Matcher != a.Matcher || !edited.EnabledAt.Equal(a.EnabledAt) {
		t.Fatalf("rename goal: %d %s", code, body)
	}
	okPair := fmt.Sprintf(`{"first_goal_id":%q,"second_goal_id":%q}`, a.ID, b.ID)
	if code, body := e.goalsRequest(t, http.MethodPut, e.site, "/funnel", okPair); code != 204 {
		t.Fatalf("funnel setup: %d %s", code, body)
	}
	if code, body := e.goalsRequest(t, http.MethodPatch, e.site, "/goals/"+a.ID.String(), `{"archive":true}`); code != 200 || strings.Contains(body, `"archived_at":null`) {
		t.Fatalf("archive goal: %d %s", code, body)
	}
	if code, body := e.goalsRequest(t, http.MethodGet, e.site, "/goals", ""); code != 200 || !strings.Contains(body, `"funnel":null`) {
		t.Fatalf("archive must disable the relevant funnel: %d %s", code, body)
	}
	owner, root, site, key := e.prin, e.biz, e.site, e.key
	e.seedTenant(t, ctx)
	foreign, err := telemetry.NewService(e.tdb.App, nil).CreateClient(ctx, e.prin, e.biz, telemetry.KindAnalytics,
		"Foreign site", false, []string{"https://example.net"})
	if err != nil {
		t.Fatal(err)
	}
	e.site = foreign.ID
	foreignGoal := e.createTestGoal(t, "Foreign signup", "event", "signup")
	e.prin, e.biz, e.site, e.key = owner, root, site, key
	for _, tc := range []struct{ method, suffix, body string }{
		{"GET", "/goals", ""},
		{"POST", "/goals", `{"name":"Signup","kind":"event","matcher":"signup"}`},
		{"PATCH", "/goals/" + foreignGoal.ID.String(), `{"name":"Denied"}`},
		{"PUT", "/funnel", okPair},
		{"GET", "/conversions?goal_id=" + foreignGoal.ID.String(), ""},
		{"GET", "/pages-by-country?country=unknown", ""},
	} {
		missing, missingBody := e.goalsRequest(t, tc.method, uuid.New(), tc.suffix, tc.body)
		cross, crossBody := e.goalsRequest(t, tc.method, foreign.ID, tc.suffix, tc.body)
		if missing != 404 || cross != missing || crossBody != missingBody {
			t.Fatalf("%s %s leaked site state: %d %s / %d %s", tc.method, tc.suffix, missing, missingBody, cross, crossBody)
		}
	}
	for _, tc := range []struct{ method, suffix, body string }{
		{"PATCH", "/goals/" + foreignGoal.ID.String(), `{"archive":true}`},
		{"GET", "/conversions?goal_id=" + foreignGoal.ID.String(), ""},
		{"PUT", "/funnel", fmt.Sprintf(`{"first_goal_id":%q,"second_goal_id":%q}`, b.ID, foreignGoal.ID)},
	} {
		if code, body := e.goalsRequest(t, tc.method, site, tc.suffix, tc.body); code != 404 {
			t.Fatalf("%s %s foreign goal: %d %s", tc.method, tc.suffix, code, body)
		}
	}
	// Membership grants RLS visibility, but a read-only delegate cannot edit this site's goals.
	readRole, readPrincipal, account := uuid.New(), uuid.New(), uuid.New()
	for _, row := range []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO role(id,tenant_root_id,key,name,is_locked,created_at) VALUES ($1,$2,'analytics_reader','Analytics reader',false,now())", []any{readRole, root}},
		{"INSERT INTO role_permission(role_id,permission_key) VALUES ($1,'telemetry.read')", []any{readRole}},
		{"INSERT INTO account(id,email,display_name,status,created_at,updated_at,email_verified_at) VALUES ($1,$2,'Reader','active',now(),now(),now())", []any{account, readPrincipal.String() + "@x.test"}},
		{"INSERT INTO principal(id,kind,account_id,created_at) VALUES ($1,'human',$2,now())", []any{readPrincipal, account}},
		{"INSERT INTO membership(principal_id,business_id,tenant_root_id,role_id,granted_at) VALUES ($1,$2,$2,$3,now())", []any{readPrincipal, root, readRole}},
	} {
		if _, err := e.tdb.Super.Exec(ctx, row.sql, row.args...); err != nil {
			t.Fatal(err)
		}
	}
	e.prin = readPrincipal
	if code, body := e.goalsRequest(t, http.MethodGet, site, "/goals", ""); code != 200 {
		t.Fatalf("read-only goal list: %d %s", code, body)
	}
	for _, update := range []struct{ method, suffix, body string }{
		{"POST", "/goals", `{"name":"Denied","kind":"event","matcher":"signup"}`},
		{"PATCH", "/goals/" + b.ID.String(), `{"archive":true}`},
		{"PUT", "/funnel", `{"first_goal_id":null,"second_goal_id":null}`},
	} {
		if code, body := e.goalsRequest(t, update.method, site, update.suffix, update.body); code != 404 {
			t.Fatalf("reader wrote goal settings: %d %s", code, body)
		}
	}

}
