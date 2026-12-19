package site

import (
	"net/mail"
	"regexp"
	"strings"
)

// Contact form messages that look like spam but may be a person's are
// still delivered, marked: their subject starts with "[Possible spam]" and
// an X-Yggstore-Spam header and a line at the end say why, so the owner
// (and their mail program's filters) can tell. A post that is surely a
// robot's is dropped instead (junk, in contact.go).
const spamMark = 3 // a message scoring this much is marked

var (
	disposable = map[string]bool{
		"merepost.com": true, "mailinator.com": true, "guerrillamail.com": true, "sharklasers.com": true,
		"yopmail.com": true, "temp-mail.org": true, "10minutemail.com": true, "trashmail.com": true,
		"getnada.com": true, "dispostable.com": true, "maildrop.cc": true, "tempmail.com": true,
		// Domains seen sending only spam to the group's forms.
		"zapovedniki.com": true, "analismail.com": true, "firsthidden.com": true, "ishowfirstmail.com": true,
		"blackfirsta.com": true, "glorzomail.com": true, "xgetgrows.store": true, "wormail888.com": true,
		"sleezechic.com": true, "meetincome.com": true, "alazsec.org": true, "maxxspace.com": true,
		"vip-diplomym.shop": true, "redmoorhouse.com": true,
	}
	// Free mail in Russia: the group's sites are South African, and every
	// message from these has been spam.
	russianMail = []string{".ru", ".su", ".рф"}
	// Companies whose every message is the same pitch.
	pitchers = []string{"leadgen", "leadgeneration", "freeb2bdata", "international-saas"}
	// Field names a robot adds, copied from WordPress plugins' forms, which
	// no group site has.
	botFields = []string{"ak_js", "ak_hp", "ak_bib", "ak_fp", "_wpcf7", "wpforms", "g-recaptcha"}
	// What sales pitches say, and real enquiries hardly ever do.
	pitches = []string{"seo", "backlink", "search engine", "first page of google", "rank higher", "used your contact form",
		"your contact form", "lead generation", "web design", "redesign your website", "guest post", "luxury", "replica",
		"crypto", "bitcoin", "casino", "loan", "credit available", "unsubscribe", "opt out", "opt-out", "limited time"}
	// Blog-comment spam, sent to sites that have no blog.
	blogTalk = []string{"your blog", "my blog", "this blog", "this post", "keep up the writing", "keep up the good work",
		"my homepage", "my web site", "my website:", "blogging", "your content"}
	blogWord = regexp.MustCompile(`\bblog`)
	adult    = regexp.MustCompile(`(?i)xnxx|xvideos|xhamster|pornhub|\bporn|\bsexcam|\bescort`)
	// Spam that comes in one fixed form.
	templates = []string{"feedback regarding your services",
		// lead-generation pitches, in many wordings
		"if i were a real customer", "if i were a customer", "if i were a new customer", "if i were a buyer",
		"imagine i'm a customer", "imagine i'm a new customer", "imagine i’m a customer", "imagine i’m a new customer",
		"is your business optimized",
		// get-rich and crypto stories
		"000 per month", "telegra.ph", "the rise of blsp", "decision to relocate to portugal",
		// fake payment notices, to get a link clicked
		"can't get a hold of you", "can’t get a hold of you", "cant get a hold of you",
		"noticed your website while", "free b2b data", "companyscout",
		"free spins", "kazino", "aviator oyunu", "betting", "jackpot", "promocode", "harem",
	}
	// A robot's made-up name: "MichaelSob" with "MichaelSobXF", "AlanKitGM".
	botSuffix = regexp.MustCompile(`[a-z][A-Z]{2}$`)
	cyrillic  = regexp.MustCompile(`\p{Cyrillic}`)
	han       = regexp.MustCompile(`\p{Han}`)
	// Scripts the robots that ask "your price?" in every language use,
	// and the group's sites' customers don't.
	farScript  = regexp.MustCompile(`[\p{Georgian}\p{Armenian}\p{Thai}\p{Hangul}\p{Hiragana}\p{Katakana}\p{Khmer}\p{Lao}\p{Myanmar}\p{Sinhala}\p{Tibetan}\p{Mongolian}]`)
	letter     = regexp.MustCompile(`\p{L}`)
	digits     = regexp.MustCompile(`[0-9]`)
	longWord   = regexp.MustCompile(`\b[a-z]{16,}\b`)
	htmlRe     = regexp.MustCompile(`(?i)<a\s+href|</a>|<img\s|\[url=`)
	linkRe     = regexp.MustCompile(`(?i)\b(?:https?://|www\.)([a-z0-9.-]+\.[a-z]{2,})`)
	gibberish  = regexp.MustCompile(`^[a-z0-9]{4,12}$`)
	hasDigit   = regexp.MustCompile(`[0-9]`)
	hasVowel   = regexp.MustCompile(`[aeiouy]`)
	pitchWords = func() []*regexp.Regexp {
		var out []*regexp.Regexp
		for _, p := range pitches {
			out = append(out, regexp.MustCompile(`\b`+regexp.QuoteMeta(p)+`\b`))
		}
		return out
	}()
)

// onlyBotFields: every field is one another site's form adds ("ak_js"), so
// nobody wrote anything.
func onlyBotFields(fields []field) bool {
	n := 0
	for _, f := range fields {
		if strings.HasPrefix(f.name, "_") {
			continue
		}
		bot := false
		for _, b := range botFields {
			bot = bot || strings.HasPrefix(strings.ToLower(f.name), b)
		}
		if !bot {
			return false
		}
		n++
	}
	return n > 0
}

// LooksLikeSpam says whether a delivered contact form message (its text, as
// contactMessage wrote it) scores as spam, and why.
func LooksLikeSpam(site, text string) (bool, []string) {
	score, why := TextSuspicion(site, text)
	return score >= spamMark, why
}

func hasAnySuffix(s string, list []string) bool {
	for _, x := range list {
		if strings.HasSuffix(s, x) {
			return true
		}
	}
	return false
}

func containsAny(s string, list []string) bool {
	for _, x := range list {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

// TextSuspicion scores a contact form message as it was delivered: the
// "name: value" lines contactMessage writes, read back into fields. It is
// how a mailbox checks messages again with newer rules.
func TextSuspicion(site, text string) (int, []string) {
	return suspicion(site, fieldsFromText(text))
}

var fieldLine = regexp.MustCompile(`^([A-Za-z0-9_.\-]{1,64}):(?: (.*))?$`) // form field names have no spaces

// fieldsFromText reads back the fields contactMessage wrote: "name: value"
// on one line, or "name:" with the value on the lines after, up to a blank
// line before the next field. It stops at the "-- " signature line.
func fieldsFromText(text string) []field {
	var out []field
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	multi := false // the last field's value goes on
	for i, l := range lines {
		if l == "-- " || l == "--" {
			break
		}
		m := fieldLine.FindStringSubmatch(l)
		newField := m != nil && (!multi || i == 0 || lines[i-1] == "")
		if newField && strings.HasSuffix(l, ":") && i+1 < len(lines) && lines[i+1] == "" && multi {
			newField = false
		}
		switch {
		case newField:
			out = append(out, field{name: m[1], value: m[2]})
			multi = m[2] == "" && strings.HasSuffix(l, ":")
		case multi && len(out) > 0:
			out[len(out)-1].value += "\n" + l
		}
	}
	for i := range out {
		out[i].value = strings.TrimSpace(out[i].value)
	}
	return out
}

// suspicion scores a post to site, with the reasons.
func suspicion(site string, fields []field) (int, []string) {
	score, why := 0, []string{}
	add := func(n int, reason string) { score, why = score+n, append(why, reason) }
	var message strings.Builder
	odd := 0
	var names []string
	asked, said := false, false // a message field, and something in it
	for _, f := range fields {
		n, v := strings.ToLower(f.name), strings.TrimSpace(f.value)
		for _, b := range botFields {
			if strings.HasPrefix(n, b) {
				add(2, "a field from another site's form ("+f.name+")")
				break
			}
		}
		if strings.HasPrefix(n, "_") {
			continue
		}
		if n == "email" {
			if a, err := mail.ParseAddress(v); err == nil {
				_, domain, _ := strings.Cut(strings.ToLower(a.Address), "@")
				switch {
				case disposable[domain]:
					add(2, "a throwaway email address")
				case hasAnySuffix(domain, russianMail):
					add(3, "a Russian email address")
				case containsAny(domain, pitchers):
					add(3, "a company that only sends pitches")
				}
			}
			continue
		}
		if strings.Contains(n, "phone") || strings.Contains(n, "tel") || n == "number" || n == "mobile" || n == "cell" {
			// Russian numbers written the Russian way, 8 and ten digits
			// ("89031234567"); South African ones have ten digits.
			if d := strings.Join(digits.FindAllString(v, -1), ""); len(d) == 11 && d[0] == '8' && !strings.HasPrefix(v, "+") {
				add(2, "a Russian phone number")
			}
			continue
		}
		if strings.Contains(n, "name") {
			names = append(names, v)
		}
		if n == "message" || n == "comment" || n == "comments" || n == "enquiry" || n == "inquiry" {
			asked = true
			said = said || v != ""
		}
		// A word of random letters and digits ("pey0kf") where a person
		// writes words.
		lv := strings.ToLower(v)
		if gibberish.MatchString(lv) && (hasDigit.MatchString(lv) || !hasVowel.MatchString(lv)) {
			odd++
		}
		message.WriteString(lv + "\n")
	}
	if odd > 0 {
		add(min(odd, 2), "random letters where words go")
	}
	for i, a := range names {
		if botSuffix.MatchString(a) && !strings.Contains(a, " ") {
			add(3, "a robot's made-up name ("+a+")")
			break
		}
		if i > 0 && a != "" && a == names[i-1] && len(a) > 3 {
			add(2, "the same first and last name")
			break
		}
	}
	if asked && !said {
		add(3, "no message")
	}
	if onlyBotFields(fields) {
		add(3, "nothing written")
	}
	text := message.String()
	if n := len(longWord.FindAllString(text, -1)); n >= 2 {
		add(3, "strings of random letters")
	}
	if l := len(letter.FindAllString(text, -1)); l > 0 {
		if c := len(cyrillic.FindAllString(text, -1)); c >= 10 && c*3 >= l {
			add(4, "written in Russian")
		} else if h := len(han.FindAllString(text, -1)); h >= 10 && h*3 >= l {
			add(4, "written in Chinese")
		} else if f := len(farScript.FindAllString(text, -1)); f >= 5 {
			add(4, "written in a script nobody here writes")
		}
	}
	for _, m := range linkRe.FindAllStringSubmatch(text, -1) {
		d := strings.TrimPrefix(strings.ToLower(m[1]), "www.")
		if d != strings.TrimPrefix(site, "www.") && !strings.HasSuffix(d, "."+strings.TrimPrefix(site, "www.")) {
			add(1, "a link to another site")
			break
		}
	}
	if htmlRe.MatchString(text) {
		add(2, "HTML in the message")
	}
	if adult.MatchString(text) {
		add(3, "adult words")
	}
	for _, t := range templates {
		if strings.Contains(text, t) {
			add(3, "a spam template ("+t+")")
			break
		}
	}
	blog := 0
	if blogWord.MatchString(text) {
		blog = 2 // the sites have no blog
	}
	for _, b := range blogTalk {
		if strings.Contains(text, b) {
			blog++
		}
	}
	if blog > 0 {
		add(min(blog, 3), "blog-comment talk")
	}
	matched := 0
	for i, re := range pitchWords {
		if re.MatchString(text) {
			matched++
			if matched == 1 {
				why = append(why, "sales words ("+pitches[i]+")")
			}
		}
	}
	score += min(matched, 2)
	return score, why
}
