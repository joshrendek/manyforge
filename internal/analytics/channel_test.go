package analytics

import "testing"

func TestAcquisitionChannel(t *testing.T) {
	cases := []struct {
		name, referrer, query, want string
	}{
		{"paid wins", "chatgpt.com", "utm_medium=CPC", "paid"},
		{"chatgpt", "https://www.chatgpt.com:8443/path", "", "ai_assistant"},
		{"perplexity", "perplexity.ai", "", "ai_assistant"},
		{"gemini before google", "https://Gemini.Google.com./app", "", "ai_assistant"},
		{"copilot", "copilot.microsoft.com", "", "ai_assistant"},
		{"claude", "claude.ai", "", "ai_assistant"},
		{"regional google", "www.google.co.in", "", "organic_search"},
		{"google subdomain", "www.news.google.com", "", "organic_search"},
		{"false suffix", "fakegoogle.com", "", "referral"},
		{"false prefix", "google.com.example.net", "", "referral"},
		{"social", "l.facebook.com", "", "social"},
		{"organic tag", "", "utm_medium=organic", "organic_search"},
		{"social tag", "", "utm_medium=social", "social"},
		{"AI tag", "", "utm_source=ChatGPT", "ai_assistant"},
		{"unchecked tags", "", "utm_campaign=press", "referral"},
		{"external host", "example.net", "", "referral"},
		{"no evidence", "", "", "direct"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := acquisitionChannel(referrerHost(tc.referrer), ParseUTM(tc.query)); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
