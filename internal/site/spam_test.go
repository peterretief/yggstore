package site

import (
	"strings"
	"testing"
	"time"
)

func TestSpamScore(t *testing.T) {
	for _, c := range []struct {
		what   string
		fields []field
		marked bool
	}{
		{"random letters from a throwaway address", []field{{"name", "Bob"}, {"email", "2ry~e95v0d4d2y@merepost.com"}, {"subject", "s0z7jz"}, {"message", "if355b"}}, true},
		{"a pitch with WordPress's field", []field{{"ak_js", "1793646512531"}, {"email", "support@decentgears.example"},
			{"message", "We have curated a stunning collection of luxury-inspired bags. Explore it at www.decentgears.example."}}, true},
		{"an SEO pitch", []field{{"name", "Sam"}, {"email", "sam@seo.example"},
			{"message", "I used your contact form to say: our SEO gets you on the first page of Google. See https://seo.example"}}, true},
		{"a customer about marketing, with their site", []field{{"name", "Anna"}, {"email", "anna@shop.example"},
			{"message", "We'd like bulk SMS for our marketing and leads. Our shop is https://shop.example. Can you quote?"}}, false},
		{"a blog comment with a porn link in HTML", []field{{"name", "Louvenia"}, {"email", "lou@mail.example"}, {"subject", "About Messagemate"},
			{"message", "Its noot my first time to pay a quick visit this ite (<a href=\"https://go.xvideos.example/\">here</a>), i am viisiting this weeb site dailly."}}, true},
		{"a blog comment without links", []field{{"name", "Adrianna"}, {"email", "a@mail.example"},
			{"message", "My brother recommended I woyld like this web site. This post actually made my day. Keep up the writing!"}}, false},
		{"the feedback template", []field{{"name", "Diana Doyle"}, {"email", "anita8cda@alazsec.example"}, {"subject", "Feedback regarding your services"},
			{"message", "one of my hobbies is poetry. and when i'm writing poems this works great."}}, true},
		{"a blog compliment", []field{{"name", "Steve"}, {"email", "steve@mail.example"}, {"subject", "About Messagemate"},
			{"message", "I love your blog.. very nice colors & theme. Did you design this website yourself? I'm looking to design my own blog."}}, true},
		{"a price question in another language", []field{{"name", "Robertirobe"}, {"message", "Kaixo, zure prezioa jakin nahi nuen."}}, false},
		{"a short quote request", []field{{"name", "Thabo"}, {"message", "Please quote me for 5,000 SMSes a month"}}, false},
		{"a short real message", []field{{"name", "Thabo"}, {"email", "thabo@mail.example"}, {"message", "Please call me"}}, false},
		{"a link back to the site", []field{{"name", "Lee"}, {"message", "About https://messagemate.co.za/pricing: is VAT included?"}}, false},
	} {
		score, why := suspicion("messagemate.co.za", c.fields)
		if (score >= spamMark) != c.marked {
			t.Errorf("%s: score %d (%v), marked %v", c.what, score, why, !c.marked)
		}
	}
	raw := string(contactMessage("example.org", "", "192.0.2.1", "/", []field{{"email", "x@merepost.com"}, {"message", "dmgqde"}, {"subject", "pey0kf"}}, time.Now()))
	if !strings.Contains(raw, "Subject: [Possible spam] [example.org]") || !strings.Contains(raw, "X-Yggstore-Spam: possible") ||
		!strings.Contains(raw, "Marked as possible spam") {
		t.Fatalf("not marked:\n%s", raw)
	}
	raw = string(contactMessage("example.org", "", "192.0.2.1", "/", []field{{"name", "Anna"}, {"message", "Hello there"}}, time.Now()))
	if strings.Contains(raw, "Possible spam") || strings.Contains(raw, "X-Yggstore-Spam") {
		t.Fatalf("a real message marked:\n%s", raw)
	}
}

// Messages like those the group's forms got in December 2026, read back from
// the text a mailbox holds: the robots' and the people's.
func TestLooksLikeSpam(t *testing.T) {
	msg := func(lines ...string) string {
		return strings.Join(lines, "\n") + "\n\n-- \nSent with the contact form on https://messagemate.co.za/contact.html from 192.0.2.1, 19 Dec 2026 09:05 SAST.\n"
	}
	for _, c := range []struct {
		what string
		text string
		spam bool
	}{
		{"Russian, a made-up name, a Russian number and address", msg("firstName: MichaelSob", "lastName: MichaelSobXF", "number: 86752332735",
			"email: someone@mail.example.ru", "message: Манасян Ирина Сергеевна http://www.clinic.example.ru/page"), true},
		{"Russian, from a spam domain", msg("firstName: Pn", "lastName: n_fiPn", "number: 5668427", "email: uglmzjoavPn@zapovedniki.com",
			"message:", "Решил купить живую ёлку Нордман и столкнулся с тем, что цены везде разные.", ""), true},
		{"no message, a robot's name", msg("firstName: Documentjqn", "lastName: xzusafme3tegxsxGP", "number: 89031234567",
			"email: someone@gmail.example", "message: ", "submit: "), true},
		{"the lead-generation pitch", msg("name: Elton Mohammad", "email: hello@ultraleadgeneration.example", "message:",
			"Hey there,", "", "A quick experiment: this message came through your website's contact form. If I were a real customer, would you call me back in the next 5 minutes?", ""), true},
		{"get rich", msg("firstName: Jeremybexia", "lastName: JeremybexiaRX", "number: 84976718645", "email: x@gmail.example",
			"message: READ THE NEWS AND EARN $50,000,000 PER MONTH https://telegra.ph/Read-the-latest-news"), true},
		{"a fake payment notice", msg("firstName: Blondell", "lastName: Marx", "number: 353396354", "email: b@googlemail.example",
			"message: Hi, I can't get a hold of you, I have attached the proof of payment as requested. Please deliver ASAP https://files.example/x"), true},
		{"random letters", msg("name: Stevenbib", "email: s@gmx.example", "message: Gfihudwgfyehjwowjifwhu fuehiqokewwfueiweqijwihrwu ifwiqdjwrhwijwijwirhwu diode.co.za"), true},
		{"only WordPress's field", msg("ak_js: 1793578947523"), true},
		{"a price question in Georgian", msg("name: Robertirobe", "email: r@gmail.example", "message:", "Hi, მინდოდა ვიცოდე თქვენი ფასი.", ""), true},
		{"Azerbaijani casino", msg("firstName: Mn", "lastName: a_rcMn", "number: 2919172", "email: x@zapovedniki.com",
			"message: Aviator oyunu oynamaq istəyənlərə bu oyun haqqında bir neçə məsləhət"), true},

		{"a rugby scoreboard", msg("firstName: Sipho", "lastName: Ndlovu", "number: +27720000000", "email: j@gmail.example", "message: Rugby score board"), false},
		{"an indoor soccer scoreboard", msg("name: Themba", "phone: 0680000000", "email: m@gmail.example", "subject: Digital score board for indoor soccer",
			"message: Scope of work : 2m x 3 m"), false},
		{"a school's quote", msg("name: Lerato Mokoena", "phone: 0600000000", "email: sales@school.example", "subject: Quote for scoreboard at school",
			"message:", "Good day can you please send me a quotation for a scoreboard for our school, with home and guest scores and a timer.", ""), false},
		{"a notice board price", msg("name: Jan van Wyk", "phone: 0820000000", "email: robbie@fuel.example", "subject: Notice board", "message: Price on a NB300 Board please"), false},
		{"a sign-up from an app", msg("invite: 048566ab80f568e09e4d336a0eae03a9", "passkey: pk-b1f001f38c21bca5b9b5db3458087512ed8ed0279c4ceee85655a6855360d0d9.json",
			"proof: 2095e4388c82126a1911860aa0d7a47928473818"), false},
	} {
		spam, why := LooksLikeSpam("messagemate.co.za", c.text)
		if spam != c.spam {
			t.Errorf("%s: spam %v (%v)", c.what, spam, why)
		}
	}
}

func TestFieldsFromText(t *testing.T) {
	text := "name: Anna\nemail: anna@shop.example\nmessage:\nFirst line.\n\nSecond paragraph: with a colon.\n\nphone: 0820000000\n\n-- \nSent with the contact form.\n"
	got := fieldsFromText(text)
	want := []field{{"name", "Anna"}, {"email", "anna@shop.example"}, {"message", "First line.\n\nSecond paragraph: with a colon."}, {"phone", "0820000000"}}
	if len(got) != len(want) {
		t.Fatalf("%q", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("field %d: %q, want %q", i, got[i], want[i])
		}
	}
}
