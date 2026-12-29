package main

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
)

type config struct {
	token  string
	chats  map[int64]bool
	exempt map[int64]bool
	owners map[int64]bool
	dryRun bool
	rules  *rules
}

func readConfig() (config, error) {
	var c config
	c.token = strings.TrimSpace(os.Getenv("TELEGRAM_BOT_TOKEN"))
	if !regexp.MustCompile(`^[0-9]+:[a-zA-Z0-9_-]+$`).MatchString(c.token) {
		return c, errors.New("set TELEGRAM_BOT_TOKEN to a token from @BotFather")
	}
	var err error
	if c.chats, err = readIDs("ALLOWED_CHATS", true); err != nil {
		return c, err
	}
	if c.exempt, err = readIDs("EXEMPT_USERS", false); err != nil {
		return c, err
	}
	if c.dryRun, err = readBool("DRY_RUN", false); err != nil {
		return c, err
	}
	if c.owners, err = readIDs("SUPER_ADMINS", false); err != nil {
		return c, err
	}
	builtin, err := readBool("BUILTIN_RULES", true)
	if err != nil {
		return c, err
	}
	var keywords, patterns []string
	if v := strings.TrimSpace(os.Getenv("BLOCK_KEYWORDS")); v != "" {
		keywords = strings.Split(strings.ReplaceAll(v, "，", ","), ",")
	}
	if v := strings.TrimSpace(os.Getenv("BLOCK_REGEX")); v != "" {
		patterns = append(patterns, v)
	}
	c.rules, err = newRules(builtin, keywords, patterns)
	return c, err
}

func readIDs(key string, negative bool) (map[int64]bool, error) {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return nil, nil
	}
	ids := make(map[int64]bool)
	for _, field := range strings.Split(value, ",") {
		id, err := strconv.ParseInt(strings.TrimSpace(field), 10, 64)
		if err != nil || id == 0 || (id < 0) != negative {
			if negative {
				return nil, fmt.Errorf("%s must be comma-separated negative group IDs", key)
			}
			return nil, fmt.Errorf("%s must be comma-separated positive user IDs", key)
		}
		ids[id] = true
	}
	return ids, nil
}

func readBool(key string, fallback bool) (bool, error) {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback, nil
	}
	flag, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s must be true or false", key)
	}
	return flag, nil
}
