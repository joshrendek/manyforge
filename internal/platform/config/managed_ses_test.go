package config

import "testing"

func TestManagedSESConfiguration(t *testing.T) {
	const prefix = "MANYFORGE_MANAGED_SES_"
	const arn = "arn:aws:sns:us-east-1:123456789012:"
	for k, v := range map[string]string{"REGION": "us-east-1", "CONFIGURATION_SET": "test", "FEEDBACK_TOPIC": arn + "feedback", "RECEIPT_TOPIC": arn + "inbound", "BUCKET": "mailbox-test", "PREFIX": "receipts/", "ACCOUNT_RPS": "5", "BUSINESS_RPS": "2", "ACCESS_KEY_ID": "", "SECRET_ACCESS_KEY": ""} {
		t.Setenv(prefix+k, v)
	}
	if _, err := loadManagedSES(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ key, value string }{
		{"REGION", "eu-west-1"},
		{"CONFIGURATION_SET", ""},
		{"FEEDBACK_TOPIC", arn + "inbound"},
		{"RECEIPT_TOPIC", "arn:aws:sns:us-east-1:999999999999:inbound"},
		{"RECEIPT_TOPIC", ""},
		{"FEEDBACK_TOPIC", "invalid"},
		{"PREFIX", "incoming/../"},
		{"ACCOUNT_RPS", "invalid"},
		{"ACCOUNT_RPS", "-1"},
		{"BUSINESS_RPS", "invalid"},
		{"BUSINESS_RPS", "-1"},
		{"BUSINESS_RPS", "6"},
		{"SECRET_ACCESS_KEY", "unpaired"},
		{"ACCESS_KEY_ID", "unpaired"},
	} {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			t.Setenv(prefix+tc.key, tc.value)
			if _, err := loadManagedSES(); err == nil {
				t.Fatal("accepted invalid managed SES configuration")
			}
		})
	}
}

func TestManagedSESMasterKeysRequiredOnlyForServer(t *testing.T) {
	cfg := Config{ManagedSES: ManagedSES{Region: "us-east-1"}}
	if cfg.ValidateServe() == nil {
		t.Fatal("server accepted missing keys")
	}
	cfg.MailingMasterKey = make([]byte, 32)
	cfg.DKIMMasterKey = make([]byte, 32)
	if err := cfg.ValidateServe(); err != nil {
		t.Fatal(err)
	}
}
