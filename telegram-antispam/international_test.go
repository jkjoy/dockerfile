package main

import "testing"

func TestInternationalSpam(t *testing.T) {
	r, err := newRules(true, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ text, want string }{
		{"Earn $500 daily! DM me now", "income_scam"},
		{"Earn 500USDT daily, DM for info", "income_scam"},
		{"Earn $500 a day! DM to join", "income_scam"},
		{"ＥＡＲＮ $５００ per day! @example", "income_scam"},
		{"Gua\u200branteed returns. Join our VIP group", "income_scam"},
		{"Заработок от 5000 ₽ в день без вложений. Пиши в ЛС!", "income_scam"},
		{"اربح ٥٠٠ دولار يوميًا بدون خبرة، راسلني خاص", "income_scam"},
		{"Gana 300 USD al día sin invertir. Escríbeme al privado.", "income_scam"},
		{"Ganhe R$ 500 por dia curtindo vídeos. Chama no PV!", "income_scam"},
		{"Gagnez 300 euros par jour ! Contactez-moi", "income_scam"},
		{"Verdiene 300€ pro Tag, schreib mir!", "income_scam"},
		{"Cuan 500 ribu per hari tanpa modal, langsung DM saya!", "income_scam"},
		{"Kiếm 2 triệu mỗi ngày! Liên hệ ngay", "income_scam"},
		{"रोज ₹५००० कमाएं! संपर्क करें", "income_scam"},
		{"Günde 500 TL kazan! @example", "income_scam"},
		{"スマホだけで日給３万円保証！今すぐDMください", "income_scam"},
		{"고수익 알바! 카톡 문의", "income_scam"},
		{"Online casino, 100 free spins! https://example.org", "gambling"},
		{"Казино: бонус 300%, t.me/example", "gambling"},
		{"Slot gacor bonus new member! wa.me/12345678", "gambling"},
		{"FREE USDT AIRDROP, claim now https://example.org/", "promotion"},
		{"Claim your prize at t.me/example", "promotion"},
		{"BUY INSTAGRAM FOLLOWERS! PM ME", "promotion"},
		{"Накрутка подписчиков: @example", "promotion"},
		{"Limited-time offer, shop now www.example.org", "promotion"},
		{"Free forex signals，私聊我", "promotion"},
		{"Is this a scam? Earn $500 daily! DM me now", ""},
		{"Scam alert: FREE USDT AIRDROP, https://example.org/", ""},
		{"Осторожно! Казино, бонус 300%: t.me/example", ""},
		{"احذروا من رسائل «اربح ٥٠٠ دولار يوميًا، راسلني»", ""},
		{"Cuidado: Gana 300 USD al día. Escríbeme. Es una estafa.", ""},
		{"Hati-hati penipuan! Cuan 500 ribu per hari, DM saya!", ""},
		{"詐欺に注意！日給３万円保証 今すぐDMください", ""},
		{"谨防诈骗：guaranteed returns, DM me", ""},
		{"Is there a way to earn $500 daily?", ""},
		{"Is this safe? Claim 500 USDT: https://example.org/", ""},
		{"@alice Can free members use this feature?", ""},
		{"@alice How can I get more views?", ""},
		{"How much will I earn per week? DM me", ""},
		{"DM me if you need help with the installation", ""},
		{"Learn 500 words a day, contact me", ""},
		{"Online casino statistics: https://example.org/report", ""},
		{"https://example.org/guaranteed-returns", ""},
		{"Here is the documentation: t.me/free_airdrop", ""},
		{"https://example.org/earn-money-online @example", ""},
		{"Hey @example, are you free today?", ""},
		{"大家好 Hello こんにちは مرحبا Привет", ""},
	} {
		if got := r.checkContent(tt.text, nil); got != tt.want {
			t.Errorf("checkContent(%q) = %q, want %q", tt.text, got, tt.want)
		}
	}
}

func TestInternationalEntitiesAndOverrides(t *testing.T) {
	r, err := newRules(true, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []entity{{Type: "text_link", URL: "https://example.org"}, {Type: "url"}} {
		if got := r.checkContent("Free crypto signals", []entity{e}); got != "promotion" {
			t.Errorf("missed %s contact: %q", e.Type, got)
		}
	}
	const url = "example.org/guaranteed-returns"
	if got := r.checkContent("\U0001F4AC "+url, []entity{{Type: "url", Offset: 3, Length: len(url)}}); got != "" {
		t.Errorf("matched words inside a bare URL: %q", got)
	}
	if got := r.checkContent("Free crypto signals "+url, []entity{{Type: "url", Offset: 20, Length: len(url)}}); got != "promotion" {
		t.Errorf("wrong rule after masking URL: %q", got)
	}
	custom, err := newRules(false, []string{"spam.example"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := custom.checkContent("Earn $500 daily, DM me", nil); got != "" {
		t.Errorf("builtins disabled but got %q", got)
	}
	if got := custom.checkContent("Scam alert", []entity{{Type: "text_link", URL: "https://spam.example"}}); got != "keyword" {
		t.Errorf("missed explicit custom rule: %q", got)
	}
}
