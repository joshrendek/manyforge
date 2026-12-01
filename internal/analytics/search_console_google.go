package analytics

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"
	_ "time/tzdata"
	"unicode"
	"unicode/utf8"

	"golang.org/x/oauth2"
	"golang.org/x/text/language"
	"golang.org/x/text/unicode/norm"

	mfcrypto "github.com/manyforge/manyforge/internal/platform/crypto"
	"github.com/manyforge/manyforge/internal/platform/weborigin"
)

const (
	searchConsoleCallback = "/analytics/search-console/oauth"
	searchConsoleScope    = "https://www.googleapis.com/auth/webmasters.readonly"
	searchConsoleAPIRoot  = "https://www.googleapis.com/webmasters/v3"
	searchPageSize        = 25000
	searchDailyCap        = 50000
	searchMaxCount        = 1_000_000_000_000
	searchMaxToken        = 8192
)

var (
	searchPacific     = mustPacific()
	errSearchProvider = errors.New("search console provider request failed")
	errSearchGrant    = errors.New("search console authorization must be renewed")
)

func mustPacific() *time.Location {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		panic("Search Console requires America/Los_Angeles timezone data")
	}
	return loc
}

// SearchConsole keeps the Google credential and API client on the server.
type SearchConsole struct {
	auth    oauth2.Config
	client  *http.Client
	apiRoot string
	sealer  *mfcrypto.Sealer
}

func NewSearchConsole(clientID, clientSecret, baseURL string, sealer *mfcrypto.Sealer) (*SearchConsole, error) {
	origin, err := weborigin.Normalize(baseURL)
	if err != nil || clientID == "" || clientSecret == "" || sealer == nil {
		return nil, errors.New("Search Console requires valid OAuth credentials, a sealing key and the public instance origin")
	}
	return &SearchConsole{
		auth: oauth2.Config{
			ClientID: clientID, ClientSecret: clientSecret, RedirectURL: origin + searchConsoleCallback,
			Scopes: []string{searchConsoleScope}, Endpoint: oauth2.Endpoint{
				AuthURL:   "https://accounts.google.com/o/oauth2/v2/auth",
				TokenURL:  "https://oauth2.googleapis.com/token",
				AuthStyle: oauth2.AuthStyleInParams,
			},
		},
		client: &http.Client{
			Timeout:       25 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
		},
		apiRoot: searchConsoleAPIRoot,
		sealer:  sealer,
	}, nil
}

func searchGoogleError(err error) error {
	var e *oauth2.RetrieveError
	if errors.As(err, &e) && (e.ErrorCode == "invalid_grant" || e.ErrorCode == "access_denied") {
		return errSearchGrant
	}
	// OAuth error bodies can contain reflected request or credential data.
	return errSearchProvider
}

func (g *SearchConsole) exchange(ctx context.Context, code, verifier string) (*oauth2.Token, error) {
	token, err := g.auth.Exchange(context.WithValue(ctx, oauth2.HTTPClient, g.client), code, oauth2.VerifierOption(verifier))
	if err != nil {
		return nil, searchGoogleError(err)
	}
	if token.RefreshToken == "" || len(token.RefreshToken) > searchMaxToken || !token.Valid() ||
		!validSearchScope(token) {
		return nil, errSearchGrant
	}
	return token, nil
}

func validSearchScope(token *oauth2.Token) bool {
	scope, _ := token.Extra("scope").(string)
	// The response can omit scope when it is identical to the requested set.
	return scope == "" || scope == searchConsoleScope
}

func (g *SearchConsole) refresh(ctx context.Context, refresh string) (*oauth2.Token, error) {
	tok, err := g.auth.TokenSource(context.WithValue(ctx, oauth2.HTTPClient, g.client),
		&oauth2.Token{RefreshToken: refresh}).Token()
	if err != nil {
		return nil, searchGoogleError(err)
	}
	if !tok.Valid() || len(tok.RefreshToken) > searchMaxToken || !validSearchScope(tok) {
		return nil, errSearchGrant
	}
	return tok, nil
}

func (g *SearchConsole) googleJSON(ctx context.Context, method, path, token string, input, output any) error {
	var body io.Reader
	if input != nil {
		raw, err := json.Marshal(input)
		if err != nil {
			return errSearchProvider
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, g.apiRoot+path, body)
	if err != nil {
		return errSearchProvider
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := g.client.Do(req)
	if err != nil {
		return errSearchProvider
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		// Google can respond with a per-user quota 403. Only permission
		// failures should disable the connector and require consent.
		if res.StatusCode == http.StatusForbidden {
			var problem struct {
				Error struct {
					Status string `json:"status"`
					Errors []struct {
						Reason string `json:"reason"`
					} `json:"errors"`
				} `json:"error"`
			}
			if json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&problem) == nil {
				for _, detail := range problem.Error.Errors {
					switch detail.Reason {
					case "userRateLimitExceeded", "rateLimitExceeded", "quotaExceeded", "dailyLimitExceeded":
						return errSearchProvider
					}
				}
				if problem.Error.Status == "RESOURCE_EXHAUSTED" {
					return errSearchProvider
				}
			}
		}
		return errSearchGrant
	default:
		return errSearchProvider
	}
	const maxResponse = 32 << 20
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err != nil || len(raw) > maxResponse || json.Unmarshal(raw, output) != nil {
		return errSearchProvider
	}
	return nil
}

type searchProperty struct {
	Value  string `json:"property"`
	Origin string `json:"-"`
	Prefix string `json:"-"`
}

func searchWebURL(raw string) (*url.URL, string, bool) {
	if len(raw) > 4096 || strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return nil, "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, "", false
	}
	// Legacy HTTP Google properties are supported. Normalize the underlying
	// host and port with the same exact-host validation used by browser ingest.
	origin, err := weborigin.Normalize("https://" + u.Host)
	if err != nil {
		return nil, "", false
	}
	if u.Scheme == "http" {
		origin = "http://" + strings.TrimSuffix(strings.TrimPrefix(origin, "https://"), ":80")
		if u.Port() == "443" {
			origin += ":443"
		}
	}
	return u, origin, true
}

func parseSearchProperty(raw string) (searchProperty, bool) {
	p := searchProperty{Value: raw}
	if raw == "" || len(raw) > 1024 {
		return p, false
	}
	if domain, ok := strings.CutPrefix(raw, "sc-domain:"); ok {
		o, err := weborigin.Normalize("https://" + domain)
		if err != nil || o != "https://"+domain || strings.Contains(domain, ":") || !strings.Contains(domain, ".") {
			return p, false
		}
		p.Origin = domain
		return p, true
	}
	u, origin, ok := searchWebURL(raw)
	if !ok || u.RawQuery != "" || u.Fragment != "" {
		return p, false
	}
	p.Origin = origin
	p.Prefix = u.EscapedPath()
	if p.Prefix == "" {
		p.Prefix = "/"
	}
	return p, len(p.Prefix) <= maxPathLen
}

func (g *SearchConsole) properties(ctx context.Context, access string) ([]searchProperty, error) {
	var response struct {
		Sites []struct {
			URL        string `json:"siteUrl"`
			Permission string `json:"permissionLevel"`
		} `json:"siteEntry"`
	}
	if err := g.googleJSON(ctx, http.MethodGet, "/sites", access, nil, &response); err != nil {
		return nil, err
	}
	if len(response.Sites) > 2000 {
		return nil, errSearchProvider
	}
	properties := make([]searchProperty, 0, len(response.Sites))
	for _, site := range response.Sites {
		switch site.Permission {
		case "siteOwner", "siteFullUser", "siteRestrictedUser":
			if p, ok := parseSearchProperty(site.URL); ok {
				properties = append(properties, p)
			}
		}
	}
	return properties, nil
}

type googleSearchInput struct {
	StartDate       string   `json:"startDate"`
	EndDate         string   `json:"endDate"`
	Dimensions      []string `json:"dimensions"`
	Type            string   `json:"type"`
	DataState       string   `json:"dataState"`
	AggregationType string   `json:"aggregationType"`
	RowLimit        int      `json:"rowLimit"`
	StartRow        int      `json:"startRow"`
}

type googleSearchRow struct {
	Keys        []string `json:"keys"`
	Clicks      float64  `json:"clicks"`
	Impressions float64  `json:"impressions"`
	Position    float64  `json:"position"`
}

func (g *SearchConsole) query(ctx context.Context, access, property string, input googleSearchInput) ([]googleSearchRow, error) {
	input.Type = "web"
	input.DataState = "final"
	var out struct {
		Rows []googleSearchRow `json:"rows"`
	}
	err := g.googleJSON(ctx, http.MethodPost, "/sites/"+url.PathEscape(property)+"/searchAnalytics/query", access, input, &out)
	if len(out.Rows) > input.RowLimit {
		return nil, errSearchProvider
	}
	return out.Rows, err
}

func (g *SearchConsole) latestDate(ctx context.Context, access, property string, now time.Time) (*time.Time, error) {
	today := now.In(searchPacific)
	// A Pacific date can end before its last UTC visitor-day is closed.
	// Leaving the latest Pacific date out keeps the whole UTC cohort settled.
	input := googleSearchInput{
		StartDate: today.AddDate(0, 0, -89).Format(time.DateOnly), EndDate: today.AddDate(0, 0, -2).Format(time.DateOnly),
		Dimensions: []string{"date"}, AggregationType: "byProperty", RowLimit: 90,
	}
	rows, err := g.query(ctx, access, property, input)
	if err != nil {
		return nil, err
	}
	var latest *time.Time
	for _, r := range rows {
		if len(r.Keys) != 1 || r.Keys[0] < input.StartDate || r.Keys[0] > input.EndDate {
			return nil, errSearchProvider
		}
		day, err := time.Parse(time.DateOnly, r.Keys[0])
		if err != nil {
			return nil, errSearchProvider
		}
		if latest == nil || day.After(*latest) {
			latest = &day
		}
	}
	return latest, nil
}

type searchRowKey struct {
	Kind    string `json:"kind"`
	Origin  string `json:"origin"`
	Path    string `json:"path"`
	Country string `json:"country"`
	Query   string `json:"query"`
}

type searchImportRow struct {
	searchRowKey
	Clicks         int64   `json:"clicks"`
	Impressions    int64   `json:"impressions"`
	PositionWeight float64 `json:"position_weight"`
}

func searchCountry(raw string) string {
	if len(raw) != 3 {
		return ""
	}
	r, err := language.ParseRegion(raw)
	if err != nil {
		return ""
	}
	return cloudflareCountry(true, []string{r.String()})
}

func searchTerm(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(norm.NFKC.String(s))), " ")
}

func searchPath(path string) string {
	// The browser serializes percent-escape hex digits as supplied in the URL.
	// Keep that representation so query strings and fragments never enter the projection.
	return normalizePath(path)
}

func searchGoogleRow(raw googleSearchRow, kind string) (searchImportRow, bool) {
	var row searchImportRow
	want := 2
	if kind == "query" {
		want = 3
	}
	if len(raw.Keys) != want {
		return row, false
	}
	u, origin, ok := searchWebURL(raw.Keys[0])
	if !ok {
		return row, false
	}
	path := searchPath(u.EscapedPath())
	if !utf8.ValidString(path) {
		return row, false
	}
	if raw.Clicks < 0 || raw.Clicks > searchMaxCount || raw.Clicks != math.Trunc(raw.Clicks) ||
		raw.Impressions < 0 || raw.Impressions > searchMaxCount || raw.Impressions != math.Trunc(raw.Impressions) ||
		raw.Position < 0 || raw.Position > searchMaxCount || raw.Clicks > raw.Impressions {
		return row, false
	}
	row = searchImportRow{searchRowKey: searchRowKey{Kind: kind, Origin: origin, Path: path, Country: searchCountry(raw.Keys[1])},
		Clicks: int64(raw.Clicks), Impressions: int64(raw.Impressions), PositionWeight: raw.Position * raw.Impressions}
	if kind == "query" {
		q := raw.Keys[2]
		if len(q) > 512 || strings.IndexFunc(q, unicode.IsControl) >= 0 {
			return row, false
		}
		row.Query = searchTerm(q)
		if row.Query == "" || len(row.Query) > 512 {
			return row, false
		}
	}
	return row, true
}

func (g *SearchConsole) dayRows(ctx context.Context, access, property string, day time.Time, kind string,
	pageSize, dailyCap int) ([]searchImportRow, bool, error) {
	input := googleSearchInput{
		StartDate: day.Format(time.DateOnly), EndDate: day.Format(time.DateOnly),
		Dimensions: []string{"page", "country"}, AggregationType: "byPage",
	}
	if kind == "query" {
		input.Dimensions = append(input.Dimensions, "query")
	}
	totals := make(map[searchRowKey]searchImportRow)
	limited := false
	for {
		input.RowLimit = min(pageSize, dailyCap-input.StartRow)
		rows, err := g.query(ctx, access, property, input)
		if err != nil {
			return nil, false, err
		}
		for _, raw := range rows {
			row, ok := searchGoogleRow(raw, kind)
			if !ok {
				if len(raw.Keys) != len(input.Dimensions) {
					return nil, false, fmt.Errorf("%w: invalid daily row shape", errSearchProvider)
				}
				// Unsupported URLs and overlong queries cannot safely form keys.
				limited = true
				continue
			}
			prev := totals[row.searchRowKey]
			row.Clicks += prev.Clicks
			row.Impressions += prev.Impressions
			row.PositionWeight += prev.PositionWeight
			totals[row.searchRowKey] = row
		}
		input.StartRow += len(rows)
		limited = limited || input.StartRow == dailyCap
		if len(rows) < input.RowLimit || input.StartRow == dailyCap {
			break
		}
	}
	result := make([]searchImportRow, 0, len(totals))
	for _, row := range totals {
		result = append(result, row)
	}
	return result, limited, nil
}
