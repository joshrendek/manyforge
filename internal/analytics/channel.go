package analytics

import (
	_ "embed"
	"encoding/json"
	"slices"
	"strings"
)

//go:embed channels.json
var channelData []byte

type channelRuleSet struct {
	PaidMediums []string `json:"paid_mediums"`
	AIHosts     []string `json:"ai_hosts"`
	AITags      []string `json:"ai_tags"`
	SearchHosts []string `json:"search_hosts"`
	SearchTags  []string `json:"search_tags"`
	SocialHosts []string `json:"social_hosts"`
	SocialTags  []string `json:"social_tags"`
}

var channelRules = func() channelRuleSet {
	var rules channelRuleSet
	if err := json.Unmarshal(channelData, &rules); err != nil {
		panic("invalid embedded analytics channel rules")
	}
	return rules
}()

func acquisitionChannel(host string, utm UTM) string {
	host = strings.TrimSuffix(host, ".")
	medium, source := strings.ToLower(utm.Medium), strings.ToLower(utm.Source)
	sourceHost := strings.TrimSuffix(referrerHost(source), ".")
	switch {
	case slices.Contains(channelRules.PaidMediums, medium):
		return "paid"
	case hasChannelHost(host, sourceHost, channelRules.AIHosts) ||
		hasChannelTag(medium, source, channelRules.AITags):
		return "ai_assistant"
	case hasChannelHost(host, sourceHost, channelRules.SearchHosts) ||
		hasChannelTag(medium, source, channelRules.SearchTags):
		return "organic_search"
	case hasChannelHost(host, sourceHost, channelRules.SocialHosts) ||
		hasChannelTag(medium, source, channelRules.SocialTags):
		return "social"
	case host != "" || utm != (UTM{}):
		return "referral"
	default:
		return "direct"
	}
}

func hasChannelHost(host, source string, domains []string) bool {
	for _, domain := range domains {
		if host == domain || strings.HasSuffix(host, "."+domain) ||
			source == domain || strings.HasSuffix(source, "."+domain) {
			return true
		}
	}
	return false
}

func hasChannelTag(medium, source string, tags []string) bool {
	return slices.Contains(tags, medium) || slices.Contains(tags, source)
}
