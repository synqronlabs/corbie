// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mailbody

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// bodyType is a string-backed type, like the SMTP libraries' own body types.
type bodyType string

func TestWriterTracks8Bit(t *testing.T) {
	var dst bytes.Buffer
	writer := NewWriter(&dst)

	_, err := writer.Write([]byte("hello "))
	require.NoError(t, err)
	assert.False(t, writer.Has8Bit())

	_, err = writer.Write([]byte("wörld"))
	require.NoError(t, err)
	assert.True(t, writer.Has8Bit())
	assert.Equal(t, "hello wörld", dst.String())
}

func TestEffectiveBodyType(t *testing.T) {
	tests := []struct {
		name     string
		declared bodyType
		has8Bit  bool
		want     bodyType
	}{
		{name: "declared 8bit with ascii body downgrades", declared: Body8BitMIME, has8Bit: false, want: Body7Bit},
		{name: "declared 8bit with 8bit body is kept", declared: Body8BitMIME, has8Bit: true, want: Body8BitMIME},
		{name: "7bit is kept", declared: Body7Bit, has8Bit: false, want: Body7Bit},
		{name: "binarymime is kept", declared: BodyBinaryMIME, has8Bit: false, want: BodyBinaryMIME},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.want, EffectiveBodyType(test.declared, test.has8Bit))
		})
	}
}
