package main

import (
	"strings"
	"testing"
)

func TestConfig(t *testing.T) {
	for _, key := range []string{"ALLOWED_CHATS", "EXEMPT_USERS", "DRY_RUN", "BUILTIN_RULES", "BLOCK_KEYWORDS", "BLOCK_REGEX"} {
		t.Setenv(key, "")
	}
	t.Setenv("TELEGRAM_BOT_TOKEN", "123:test_token")
	c, err := readConfig()
	if err != nil || !c.rules.builtin || c.dryRun || len(c.chats) != 0 || len(c.exempt) != 0 {
		t.Fatalf("unexpected defaults: %v", err)
	}

	t.Run("custom", func(t *testing.T) {
		t.Setenv("ALLOWED_CHATS", "-1001234567890, -123")
		t.Setenv("EXEMPT_USERS", "12345678900, 5")
		t.Setenv("DRY_RUN", "true")
		t.Setenv("BUILTIN_RULES", "false")
		t.Setenv("BLOCK_KEYWORDS", "违规词一，违规词二, banned")
		t.Setenv("BLOCK_REGEX", `(?i)spam\.example\b`)
		c, err := readConfig()
		if err != nil {
			t.Fatal(err)
		}
		if !c.dryRun || c.rules.builtin || !c.chats[-1001234567890] || !c.chats[-123] || !c.exempt[12345678900] || !c.exempt[5] {
			t.Error("wrong flags or IDs")
		}
		if c.rules.checkContent("违 规词二", nil) != "keyword" || c.rules.checkContent("https://SPAM.example", nil) != "regex" {
			t.Error("custom rules not applied")
		}
	})

	for key, value := range map[string]string{
		"TELEGRAM_BOT_TOKEN": "123:test_token/private",
		"ALLOWED_CHATS":      "-100,123",
		"EXEMPT_USERS":       "0",
		"BUILTIN_RULES":      "false",
		"DRY_RUN":            "maybe",
		"BLOCK_KEYWORDS":     "word,",
		"BLOCK_REGEX":        "[",
	} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, value)
			if _, err := readConfig(); err == nil || strings.Contains(err.Error(), "test_token") {
				t.Errorf("expected a safe configuration error, got %v", err)
			}
		})
	}
}
