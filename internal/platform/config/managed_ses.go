package config

import (
	"fmt"
	"os"
	"regexp"
	"strings"
)

type ManagedSES struct {
	Region, ConfigurationSet, FeedbackTopic, ReceiptTopic, Bucket, Prefix string
	AccessKeyID, SecretAccessKey                                          string
	AccountRate, BusinessRate                                             int
}

func loadManagedSES() (ManagedSES, error) {
	m := ManagedSES{
		Region:           os.Getenv("MANYFORGE_MANAGED_SES_REGION"),
		ConfigurationSet: os.Getenv("MANYFORGE_MANAGED_SES_CONFIGURATION_SET"),
		FeedbackTopic:    os.Getenv("MANYFORGE_MANAGED_SES_FEEDBACK_TOPIC"),
		ReceiptTopic:     os.Getenv("MANYFORGE_MANAGED_SES_RECEIPT_TOPIC"),
		Bucket:           os.Getenv("MANYFORGE_MANAGED_SES_BUCKET"),
		Prefix:           os.Getenv("MANYFORGE_MANAGED_SES_PREFIX"),
		AccessKeyID:      os.Getenv("MANYFORGE_MANAGED_SES_ACCESS_KEY_ID"),
		SecretAccessKey:  os.Getenv("MANYFORGE_MANAGED_SES_SECRET_ACCESS_KEY"),
	}
	if m.Region == "" {
		if m.ConfigurationSet != "" || m.ReceiptTopic != "" || m.FeedbackTopic != "" || m.Bucket != "" || m.AccessKeyID != "" || m.SecretAccessKey != "" {
			return m, fmt.Errorf("MANYFORGE_MANAGED_SES_REGION is required for managed SES")
		}
		return m, nil
	}
	if !regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]+$`).MatchString(m.Region) || !regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`).MatchString(m.ConfigurationSet) {
		return m, fmt.Errorf("managed SES requires a valid region and configuration set")
	}
	topic := regexp.MustCompile(`^arn:aws:sns:` + regexp.QuoteMeta(m.Region) + `:([0-9]{12}):[a-zA-Z0-9_-]{1,256}$`)
	a, b := topic.FindStringSubmatch(m.ReceiptTopic), topic.FindStringSubmatch(m.FeedbackTopic)
	if a == nil || b == nil || a[1] != b[1] || m.ReceiptTopic == m.FeedbackTopic {
		return m, fmt.Errorf("managed SES requires separate receipt and feedback SNS topics in the same account and region")
	}
	if !regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`).MatchString(m.Bucket) || !strings.HasSuffix(m.Prefix, "/") || strings.HasPrefix(m.Prefix, "/") || strings.Contains(m.Prefix, "..") {
		return m, fmt.Errorf("managed SES requires a bucket and a key prefix that ends in /")
	}
	if (m.AccessKeyID == "") != (m.SecretAccessKey == "") {
		return m, fmt.Errorf("managed SES requires both access keys or an AWS role")
	}
	var err error
	if m.AccountRate, err = envInt("MANYFORGE_MANAGED_SES_ACCOUNT_RPS", 10); err != nil || m.AccountRate < 1 || m.AccountRate > 1000000 {
		return m, fmt.Errorf("invalid managed SES account rate")
	}
	if m.BusinessRate, err = envInt("MANYFORGE_MANAGED_SES_BUSINESS_RPS", 5); err != nil || m.BusinessRate < 1 || m.BusinessRate > m.AccountRate {
		return m, fmt.Errorf("invalid managed SES business rate")
	}
	return m, nil
}
