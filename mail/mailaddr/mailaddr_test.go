package mailaddr

import (
	"errors"
	"testing"
)

func TestParseEnvelopeAcceptsRFC5321Forms(t *testing.T) {
	// LocalPart is stored in unquoted semantic form; String restores the RFC 5321
	// quoting, so wantString records the wire form each case must round-trip to.
	tests := []struct {
		name       string
		address    string
		wantLocal  string
		wantDomain string
		wantString string
	}{
		{name: "dot", address: "iron.man@avengers.com", wantLocal: "iron.man", wantDomain: "avengers.com"},
		{name: "hyphen", address: "spider-man@avengers.com", wantLocal: "spider-man", wantDomain: "avengers.com"},
		{name: "apostrophe", address: "t'challa@avengers.com", wantLocal: "t'challa", wantDomain: "avengers.com"},
		{name: "subaddress", address: "rocket+groot@avengers.com", wantLocal: "rocket+groot", wantDomain: "avengers.com"},
		{
			name:       "quoted local part",
			address:    `"Bruce 'The Hulk' Banner"@avengers.com`,
			wantLocal:  `Bruce 'The Hulk' Banner`,
			wantDomain: "avengers.com",
			wantString: `"Bruce 'The Hulk' Banner"@avengers.com`,
		},
		{
			name:       "IPv6 literal",
			address:    "vision@[IPv6:2001:db8:1ff::a0b:dbd0]",
			wantLocal:  "vision",
			wantDomain: "[IPv6:2001:db8:1ff::a0b:dbd0]",
		},
		{name: "angle brackets", address: "<iron.man@avengers.com>", wantLocal: "iron.man", wantDomain: "avengers.com"},
		{name: "uppercase domain normalized", address: "iron.man@Avengers.COM", wantLocal: "iron.man", wantDomain: "avengers.com"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			mailbox, err := ParseEnvelope(test.address)
			if err != nil {
				t.Fatalf("ParseEnvelope(%q): %v", test.address, err)
			}
			if mailbox.LocalPart != test.wantLocal || mailbox.Domain != test.wantDomain {
				t.Fatalf("ParseEnvelope(%q) = %q@%q, want %q@%q", test.address, mailbox.LocalPart, mailbox.Domain, test.wantLocal, test.wantDomain)
			}
			wantString := test.wantString
			if wantString == "" {
				wantString = test.wantLocal + "@" + test.wantDomain
			}
			if got := mailbox.String(); got != wantString {
				t.Fatalf("ParseEnvelope(%q).String() = %q, want %q", test.address, got, wantString)
			}
		})
	}
}

func TestParseEnvelopeRejectsDisplayName(t *testing.T) {
	if _, err := ParseEnvelope("Bruce Banner <hulk@avengers.com>"); !errors.Is(err, ErrDisplayName) {
		t.Fatalf("ParseEnvelope display name error = %v, want ErrDisplayName", err)
	}
}

func TestParseMailboxAcceptsDisplayName(t *testing.T) {
	mailbox, err := ParseMailbox(`Bruce Banner <hulk@avengers.com>`)
	if err != nil {
		t.Fatalf("ParseMailbox: %v", err)
	}
	if mailbox.DisplayName != "Bruce Banner" || mailbox.LocalPart != "hulk" || mailbox.Domain != "avengers.com" {
		t.Fatalf("ParseMailbox = %+v", mailbox)
	}
}

func TestFormat(t *testing.T) {
	tests := []struct {
		name    string
		mailbox string
		want    string
	}{
		{name: "plain", mailbox: "hulk@avengers.com", want: "hulk@avengers.com"},
		{name: "simple display name", mailbox: `Bruce Banner <hulk@avengers.com>`, want: `Bruce Banner <hulk@avengers.com>`},
		{name: "quoted display name", mailbox: `"Banner, Bruce" <hulk@avengers.com>`, want: `"Banner, Bruce" <hulk@avengers.com>`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			mailbox, err := ParseMailbox(test.mailbox)
			if err != nil {
				t.Fatalf("ParseMailbox(%q): %v", test.mailbox, err)
			}
			if got := Format(mailbox); got != test.want {
				t.Fatalf("Format(%q) = %q, want %q", test.mailbox, got, test.want)
			}
		})
	}
}

func TestCanonicalProviderEquivalence(t *testing.T) {
	tests := []struct {
		name      string
		address   string
		canonical string
	}{
		{name: "gmail dots and tag", address: "John.Doe+promo@gmail.com", canonical: "johndoe@gmail.com"},
		{name: "googlemail alias", address: "john.doe@googlemail.com", canonical: "johndoe@gmail.com"},
		{name: "outlook tag", address: "John.Doe+promo@outlook.com", canonical: "john.doe@outlook.com"},
		{name: "yahoo hyphen", address: "john-doe@yahoo.com", canonical: "john@yahoo.com"},
		{name: "icloud alias", address: "john.doe+tag@me.com", canonical: "john.doe@icloud.com"},
		{name: "proton alias", address: "John+tag@proton.me", canonical: "john@protonmail.com"},
		{name: "fastmail alias", address: "john+tag@fastmail.fm", canonical: "john@fastmail.com"},
		{name: "generic preserves dots", address: "John.Doe+tag@example.com", canonical: "john.doe+tag@example.com"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			canonical, err := CanonicalAddress(test.address)
			if err != nil {
				t.Fatalf("CanonicalAddress(%q): %v", test.address, err)
			}
			if canonical != test.canonical {
				t.Fatalf("CanonicalAddress(%q) = %q, want %q", test.address, canonical, test.canonical)
			}
		})
	}
}

func TestCanonicalPreservesQuotedLocalPart(t *testing.T) {
	canonical, err := CanonicalAddress(`"Bruce 'The Hulk' Banner"@avengers.com`)
	if err != nil {
		t.Fatalf("CanonicalAddress: %v", err)
	}
	want := `"bruce 'the hulk' banner"@avengers.com`
	if canonical != want {
		t.Fatalf("CanonicalAddress = %q, want %q", canonical, want)
	}
}

func TestNormalizeMailbox(t *testing.T) {
	normalized, err := NormalizeMailbox(`"Bruce 'The Hulk' Banner"@Avengers.com`)
	if err != nil {
		t.Fatalf("NormalizeMailbox: %v", err)
	}
	want := `"bruce 'the hulk' banner"@avengers.com`
	if normalized != want {
		t.Fatalf("NormalizeMailbox = %q, want %q", normalized, want)
	}
}

func TestNormalizeMailboxRejectsDisplayName(t *testing.T) {
	if _, err := NormalizeMailbox("Bruce <hulk@avengers.com>"); !errors.Is(err, ErrDisplayName) {
		t.Fatalf("NormalizeMailbox display name error = %v, want ErrDisplayName", err)
	}
}
