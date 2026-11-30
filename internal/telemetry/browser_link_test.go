package telemetry

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBrowserLinkedBatchClassification(t *testing.T) {
	cases := []struct {
		body                 string
		linked, mixed, valid bool
	}{
		{`{"analytics":[{"browser_context":null}]}`, true, false, true},
		{`{"analytics":[{"browser_context":{}},{"name":"legacy"}]}`, true, true, true},
		{`{"analytics":[{"browser_context":{}}],"crash":[]}`, true, false, false},
		{`{"analytics":[{"browser_context":{}}],"analytics":[]}`, true, false, false},
		{`{"analytics":[],"Analytics":[{"browser_context":{}}]}`, true, false, false},
		{`{"analytics":[{"props":{"browser_context":{}}}]}`, false, true, true},
		{`{"analytics":[{"BROWSER_CONTEXT":{}}]}`, true, false, true},
		{`{"analytics":[{"browser_context":{}}]}{}`, true, false, false},
	}
	for _, tc := range cases {
		_, linked, mixed, valid := readLinkedBatch([]byte(tc.body))
		if linked != tc.linked || mixed != tc.mixed || valid != tc.valid {
			t.Errorf("%s returned linked=%v mixed=%v valid=%v", tc.body, linked, mixed, valid)
		}
	}
}

func TestParseBrowserLinkedEvent(t *testing.T) {
	const event = `{"name":"signup_created","occurred_at":"2026-11-01T00:00:00Z","browser_context":{"ip":"::ffff:192.0.2.1","user_agent":"Browser 1.0"}}`
	e, ok := parseLinkedEvent(json.RawMessage(event))
	if !ok || e.Browser.IP != "192.0.2.1" || e.Browser.UserAgent != "Browser 1.0" {
		t.Fatalf("did not preserve UA and normalize IP")
	}

	cases := []string{
		strings.Replace(event, "signup_created", "pageview", 1),
		strings.Replace(event, "signup_created", "a@b.com", 1),
		strings.Replace(event, "::ffff:192.0.2.1", "192.0.2.1:443", 1),
		strings.Replace(event, "::ffff:192.0.2.1", "192.0.2.1, 192.0.2.2", 1),
		strings.Replace(event, "::ffff:192.0.2.1", "192.0.2.1/32", 1),
		strings.Replace(event, "::ffff:192.0.2.1", "fe80::1%eth0", 1),
		strings.Replace(event, "Browser 1.0", strings.Repeat("a", 1025), 1),
		strings.Replace(event, "Browser 1.0", `Browser\nUA`, 1),
		strings.Replace(event, `"name":`, `"props":{"email":"no"},"name":`, 1),
		strings.Replace(event, `"name":`, `"path":null,"name":`, 1),
		strings.Replace(event, `"name":`, `"session_id":"x","name":`, 1),
		strings.Replace(event, `"ip":`, `"IP":"192.0.2.2","ip":`, 1),
		strings.Replace(event, `"ip":`, `"extra":"bad","ip":`, 1),
		strings.Replace(event, `"name":`, `"name":"second","name":`, 1),
		strings.Replace(event, `"browser_context":`, `"BROWSER_CONTEXT":`, 1),
	}
	for _, raw := range cases {
		if _, ok := parseLinkedEvent(json.RawMessage(raw)); ok {
			t.Errorf("invalid event accepted: %.200s", raw)
		}
	}
}
