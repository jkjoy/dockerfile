package main

import (
	"regexp"
	"strings"
	"unicode"
)

// Ignore URL slugs and usernames as evidence of a pitch. They can still
// supply a contact method, and user-defined rules inspect them verbatim.
func messageWords(text string) string {
	text = address.ReplaceAllString(text, " ")
	parts := strings.FieldsFunc(text, func(c rune) bool {
		return !unicode.IsLetter(c) && !unicode.IsNumber(c) && !unicode.IsMark(c)
	})
	return " " + strings.Join(parts, " ") + " "
}

// Go's regexp word boundaries are ASCII-only. Match entire words in the
// space-padded text, including those written in non-Latin scripts.
func phrases(patterns ...string) *regexp.Regexp {
	return regexp.MustCompile(" (" + strings.Join(patterns, "|") + ") ")
}

var (
	internationalWarning = phrases(
		`beware|scam alert|scammers?|is (this |it )?(a )?scam|report (spam|this)|do not click|don t click|is (this|it) (legit|real|safe)|don t trust|do not trust`,
		`осторожно|мошенники|это (обман|мошенничество)|не переходите|احذر(وا)?|احتيال|لا تضغط`,
		`estafa|fraude|é golpe|cuidado com|arnaque|betrug|penipuan|lừa đảo|धोखाधड़ी|dolandırıcılık`,
	)
	privateInvite = phrases(
		`(dm|pm|inbox|message|contact|text) (me|us|now|for details|for info|to join)|send (me )?a dm|whatsapp (me|us)|join (our|my) (vip|premium) (group|channel)`,
		`пиши(те)? (мне|в лс|в личку)|в личные сообщения|راسلني|تواصل (معي|معنا)|راسلنا`,
		`escr[ií]beme|cont[aá]ctame|al privado|chama no (pv|privado)|me chama|contactez moi|schreib mir`,
		`dm (saya|sekarang)|hubungi (saya|kami)|inbox (ngay|mình)|liên hệ ngay|संपर्क करें|dm करें|dm at`,
	)
	earnings = phrases(
		`(earn|make|get paid|earn up to|make up to) (usd ?)?\p{Nd}+( \p{Nd}+)?( ?usdt?| dollars?| euros?)? (a |per |every )?(day|daily|week|weekly|hour|hourly)`,
		`(заработок|заработай|зарабатывай(те)?)( от| до)? \p{Nd}+( \p{Nd}+)?( руб| рублей| р| usd)? в день`,
		`(gana|ganhe|gagnez|verdiene|cuan|kiếm|اربح|اكسب)( hasta| até| r| rp)? \p{Nd}+( usd| euros?| reales| ribu| triệu| دولار)? (al día|al dia|por dia|par jour|pro tag|per hari|mỗi ngày|يوميا|يوميًا)`,
		`(रोज|रोज़|प्रतिदिन) \p{Nd}+( रुपये)? (कमाएं|कमाएँ|कमाओ)|günde \p{Nd}+ (tl )?kazan`,
	)
	investment = phrases(
		`guaranteed (daily )?(profits?|returns?|income)|risk free (investment|profit)|double your (money|bitcoin|crypto|investment)|passive income guaranteed|earn (easy )?money online`,
		`заработок без вложений|гарантированн(ый доход|ая прибыль)|прибыль без риска|ربح مضمون|أرباح مضمونة|بدون رأس مال`,
		`ganancias garantizadas|lucro garantido|rendement garanti|garantierte gewinne|keuntungan dijamin|lợi nhuận đảm bảo|गारंटीड कमाई`,
	)
	gambling = phrases(
		`casino|casinos|sports betting|slots|slot gacor|judi online|казино|ставки на спорт|كازينو|cassino|apuestas|bahis|sòng bạc`,
	)
	gamblingBonus = phrases(
		`free spins?|welcome bonus|deposit bonus|no deposit|sign up bonus|bonus code|free bets?|бонус|фриспины|бездепозитный бонус`,
		`bono de bienvenida|bônus de boas vindas|bonus new member|bonus deposit|مكافأة ترحيبية|hoşgeldin bonusu`,
	)
	promotion = phrases(
		`(buy|cheap) (telegram |instagram |tiktok |youtube )?(followers|subscribers|members|likes|views)|free (telegram|instagram|tiktok|youtube) (followers|subscribers|likes|views)|cheap telegram premium`,
		`(free|vip|premium) (crypto|forex|trading) signals|crypto (pump|giveaway)|pump and dump group|fixed matches`,
		`(free|claim your|claim|usdt|crypto) airdrop|claim (your )?(free )?(\p{Nd}+ )?(usdt|btc|bitcoin|crypto|prize|reward)|free (\p{Nd}+ )?(usdt|bitcoin|btc)`,
		`verify your telegram account|накрутка подписчиков|бесплатная раздача|купить подписчиков|comprar seguidores|beli followers|زيادة متابعين`,
	)
	sale  = phrases(`limited time offer|exclusive discount|promo code|\p{Nd}+ off|oferta limitada|скидка \p{Nd}+|diskon \p{Nd}+`)
	order = phrases(`buy now|shop now|order now|use (my|our) code|compra ahora|compre agora|закажи(те)? сейчас|beli sekarang`)

	// Japanese and Korean phrases can occur without surrounding spaces.
	eastAsianWarning = regexp.MustCompile(`詐欺|要注意|騙され|사기 주의|사기입니다`)
	eastAsianPitch   = regexp.MustCompile(`日給\s*\p{Nd}+万|必ず稼げる|利益保証|無料で稼げる|高収入副業|オンラインカジノ.{0,10}ボーナス|수익 보장|고수익 알바|하루 \p{Nd}+만원`)
	eastAsianContact = regexp.MustCompile(`dm(ください|まで|で連絡)|今すぐ登録|line追加|카톡 문의|지금 가입`)
)

func internationalMatch(words string, link, direct bool) string {
	if !link && !direct && !privateInvite.MatchString(words) && !eastAsianContact.MatchString(words) {
		return ""
	}
	switch {
	case earnings.MatchString(words) || investment.MatchString(words) || eastAsianPitch.MatchString(words):
		return "income_scam"
	case gambling.MatchString(words) && gamblingBonus.MatchString(words):
		return "gambling"
	case promotion.MatchString(words) || (sale.MatchString(words) && order.MatchString(words)):
		return "promotion"
	}
	return ""
}
