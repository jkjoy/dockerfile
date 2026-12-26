package main

import "testing"

func TestBuiltinRules(t *testing.T) {
	r, err := newRules(true, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct{ text, want string }{
		{"招聘兼职刷单", "task_scam"},
		{"刷\u200b单\n返★利，日结", "task_scam"},
		{"兼职刷单，日赚500，联系 @spam，禁止同行", "task_scam"},
		{"棋牌平台，注册送彩金！", "gambling"},
		{"日赚 ５００ 元，私·聊", "solicitation"},
		{"日.赚.５００ 联-系 @test_user", "solicitation"},
		{"免费带赚 Ｔ．ＭＥ／test", "solicitation"},
		{"低价代充 ＠ＴＥＳＴ１２３", "solicitation"},
		{"广告位出租，联系 @ad_sales", "solicitation"},
		{"有人知道兼职刷单犯法吗？", ""},
		{"刚收到刷单返利的短信", ""},
		{"我月入5000，微信余额只有50", ""},
		{"报道月入过万 https://example.org/news", ""},
		{"有兼职推荐吗？私聊我", ""},
		{"想学习棋牌规则", ""},
		{"今天终于日赚 100 元", ""},
		{"有问题可以联系 @test_user", ""},
		{"https://example.org 和 t.me/mygroup", ""},
		{"提醒大家，谨防招聘刷单返利！", ""},
		{"招聘兼职刷单是骗局", ""},
		{"", ""},
	}
	for _, tt := range tests {
		if got := r.checkContent(tt.text, nil); got != tt.want {
			t.Errorf("match(%q) = %q, want %q", tt.text, got, tt.want)
		}
	}
}

func TestCustomRules(t *testing.T) {
	r, err := newRules(false, []string{"C++", "Bad Site"}, []string{`^ID [0-9]+$`, `\b`})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct{ text, want string }{
		{"语言 Ｃ＋＋", "keyword"},
		{"Ｂａ Ｄ\u2060Ｓite", "keyword"},
		{"C", ""},
		{"刷单返利", ""},
		{"ID 123", "regex"},
		{"id 123", ""},
		{"ID123", ""},
	}
	for _, tt := range tests {
		if got := r.checkContent(tt.text, nil); got != tt.want {
			t.Errorf("match(%q) = %q, want %q", tt.text, got, tt.want)
		}
	}
}

func TestRejectUnsafeRules(t *testing.T) {
	if _, err := newRules(false, nil, nil); err == nil {
		t.Error("all rules disabled")
	}
	if _, err := newRules(true, []string{" \u200b\ufe0f"}, nil); err == nil {
		t.Error("normalized keyword matches every message")
	}
	for _, pattern := range []string{"", "  ", ".*", "a|", "["} {
		if _, err := newRules(true, nil, []string{pattern}); err == nil {
			t.Errorf("accepted %q", pattern)
		}
	}
}
