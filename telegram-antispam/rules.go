package main

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf16"
)

type rules struct {
	builtin  bool
	keywords []string
	patterns []*regexp.Regexp
}

func newRules(builtin bool, keywords []string, patterns []string) (*rules, error) {
	r := &rules{builtin: builtin}
	if !builtin && len(keywords) == 0 && len(patterns) == 0 {
		return nil, fmt.Errorf("at least one moderation rule is required")
	}
	for i, word := range keywords {
		key := normalizeKeyword(word)
		if key == "" {
			return nil, fmt.Errorf("keyword %d is empty after normalization", i+1)
		}
		r.keywords = append(r.keywords, key)
	}
	for i, pattern := range patterns {
		re, err := regexp.Compile(pattern)
		if err != nil {
			return nil, fmt.Errorf("invalid regular expression %d", i+1)
		}
		if strings.TrimSpace(pattern) == "" || re.MatchString("") {
			return nil, fmt.Errorf("regular expression %d is blank or matches empty text", i+1)
		}
		r.patterns = append(r.patterns, re)
	}
	return r, nil
}

func foldText(s string) string {
	return strings.Map(func(c rune) rune {
		switch {
		case unicode.Is(unicode.Cf, c), unicode.Is(unicode.Variation_Selector, c):
			return -1
		case c >= '！' && c <= '～':
			c -= 0xfee0
		}
		return unicode.ToLower(c)
	}, s)
}

// Keep punctuation significant for user rules, e.g. "C++" must not match "C".
func normalizeKeyword(s string) string {
	return strings.Join(strings.Fields(foldText(s)), "")
}

func (r *rules) checkContent(text string, entities []entity) string {
	if reason := r.customMatch(text); reason != "" {
		return reason
	}
	hasLink := false
	var masked []uint16
	for _, e := range entities {
		if e.Type == "url" && r.builtin {
			hasLink = true
			// Telegram offsets refer to UTF-16 units in the original text,
			// before case folding or removal of invisible characters.
			if masked == nil {
				masked = utf16.Encode([]rune(text))
			}
			if e.Offset >= 0 && e.Length > 0 && e.Length <= len(masked)-e.Offset {
				for i := e.Offset; i < e.Offset+e.Length; i++ {
					masked[i] = ' '
				}
			}
		}
		if e.Type == "text_link" && e.URL != "" {
			if reason := r.customMatch(e.URL); reason != "" {
				return reason
			}
			// A concealed link can supply the contact address of a sales pitch.
			hasLink = hasLink || address.MatchString(normalizeKeyword(e.URL))
		}
	}
	if !r.builtin || strings.TrimSpace(text) == "" {
		return ""
	}
	if masked != nil {
		text = string(utf16.Decode(masked))
	}
	return builtinMatch(foldText(text), hasLink)
}

func (r *rules) customMatch(text string) string {
	if len(r.keywords) > 0 {
		key := normalizeKeyword(text)
		for _, word := range r.keywords {
			if strings.Contains(key, word) {
				return "keyword"
			}
		}
	}
	for _, re := range r.patterns {
		if re.FindString(text) != "" {
			return "regex"
		}
	}
	return ""
}

var (
	warning = regexp.MustCompile(`谨防|警惕|当心|反诈|请勿|禁止(发布|推广|刷单|赌博)|举报(广告|诈骗|骗子|刷单)|别信|不要相信|骗局|被骗|是诈骗|是骗子|是骗人的`)
	tasks   = regexp.MustCompile(`兼职刷单|刷单(兼职|返利|返佣|赚钱)|做任务赚佣金`)
	recruit = regexp.MustCompile(`招聘|招募|急招|诚招|招人|日结|现结|秒结|立即报名`)
	casino  = regexp.MustCompile(`博彩|赌场|棋牌|真人娱乐|百家乐|娱乐城`)
	bonus   = regexp.MustCompile(`开户送|注册送|送彩金|领彩金|首充|高额返水|招代理`)
	income  = regexp.MustCompile(`(日赚|日入|月赚|月入)([0-9]{2,}|[百千万])`)
	pitch   = regexp.MustCompile(`稳赚不赔|保本高收益|免费带赚|内部投注|低价代充|有偿拉人|广告位?(招租|出租)|推广接单|低价出售|全网最低价|免费领取福利|代开发票`)
	contact = regexp.MustCompile(`联系我|私聊|私信|加我|加微|加v|进群|入群|扫码|vx[a-z0-9]|qq[0-9]|微信[a-z0-9]`)
	invite  = regexp.MustCompile(`联系|点击|点这里|报名|领取|咨询|详情|名额`)
	address = regexp.MustCompile(`@[a-z0-9_]{4,}|(?:https?://|tg://|t\.me/|telegram\.me/|wa\.me/|www\.)[^\s]*`)
)

func builtinMatch(text string, hasLink bool) string {
	// Only built-ins ignore punctuation and symbols inserted between characters.
	compact := strings.Map(func(c rune) rune {
		if unicode.IsLetter(c) || unicode.IsNumber(c) {
			return c
		}
		return -1
	}, text)
	if warning.MatchString(compact) {
		return ""
	}
	link := hasLink || address.MatchString(text)
	direct := contact.MatchString(compact)
	words := messageWords(text)
	if internationalWarning.MatchString(words) || eastAsianWarning.MatchString(words) {
		return ""
	}
	switch {
	case tasks.MatchString(compact) && (direct || link || recruit.MatchString(compact) || income.MatchString(compact)):
		return "task_scam"
	case casino.MatchString(compact) && bonus.MatchString(compact):
		return "gambling"
	case pitch.MatchString(compact) && (direct || link):
		return "solicitation"
	case income.MatchString(compact) && (direct || (link && invite.MatchString(compact))):
		return "solicitation"
	}
	return internationalMatch(words, link, direct)
}
