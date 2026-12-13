// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package smtputf8

import "testing"

func TestRequires(t *testing.T) {
	tests := []struct {
		name        string
		mailFrom    string
		recipients  []string
		headerBlock string
		want        bool
	}{
		{
			name:        "ascii envelope and headers",
			mailFrom:    "login@example.test",
			recipients:  []string{"sender@example.test"},
			headerBlock: "Subject: Test email\r\nFrom: Example <login@example.test>\r\n\r\n",
			want:        false,
		},
		{
			name:        "mime encoded word stays ascii",
			mailFrom:    "login@example.test",
			recipients:  []string{"sender@example.test"},
			headerBlock: "Subject: =?UTF-8?B?VGVzdCDigJMgZW1haWw=?=\r\n\r\n",
			want:        false,
		},
		{
			name:        "no headers",
			mailFrom:    "sender@example.test",
			recipients:  []string{"recipient@example.test"},
			headerBlock: "",
			want:        false,
		},
		{
			name:        "non ascii mail from local part",
			mailFrom:    "möhlmann@example.com",
			recipients:  []string{"recipient@example.test"},
			headerBlock: "Subject: hello\r\n\r\n",
			want:        true,
		},
		{
			name:        "non ascii recipient domain",
			mailFrom:    "sender@example.test",
			recipients:  []string{"user@例え.jp"},
			headerBlock: "Subject: hello\r\n\r\n",
			want:        true,
		},
		{
			name:        "non ascii header value",
			mailFrom:    "sender@example.test",
			recipients:  []string{"recipient@example.test"},
			headerBlock: "Subject: Test — email\r\n\r\n",
			want:        true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := Requires(test.mailFrom, test.recipients, []byte(test.headerBlock))
			if got != test.want {
				t.Fatalf("Requires(%q, %q, %q) = %v, want %v", test.mailFrom, test.recipients, test.headerBlock, got, test.want)
			}
		})
	}
}
