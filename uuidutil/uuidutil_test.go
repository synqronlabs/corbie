// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package uuidutil

import (
	"uuid"

	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNewSHA1MatchesTheRFCVectors(t *testing.T) {
	tests := []struct {
		space uuid.UUID
		data  string
		want  string
	}{
		{NameSpaceDNS, "www.example.com", "2ed6657d-e927-568b-95e1-2665a8aea6a2"},
		{NameSpaceURL, "http://example.com/", "0a300ee9-f9e4-5697-a51a-efc7fafaba67"},
	}
	for _, test := range tests {
		got := NewSHA1(test.space, []byte(test.data))
		assert.Equal(t, test.want, got.String(), test.data)
	}
}

func TestNewSHA1IsStableAndNamespaced(t *testing.T) {
	data := []byte("same input")
	assert.NotEqual(t, NewSHA1(NameSpaceURL, data), NewSHA1(NameSpaceOID, data))
	assert.Equal(t, uint8(5), NewSHA1(NameSpaceURL, data)[6]>>4)
}
