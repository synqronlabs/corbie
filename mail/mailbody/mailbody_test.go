package mailbody

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	ravenserver "github.com/synqronlabs/raven/server"
)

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
		declared ravenserver.BodyType
		has8Bit  bool
		want     ravenserver.BodyType
	}{
		{name: "declared 8bit with ascii body downgrades", declared: ravenserver.Body8BitMIME, has8Bit: false, want: ravenserver.Body7Bit},
		{name: "declared 8bit with 8bit body is kept", declared: ravenserver.Body8BitMIME, has8Bit: true, want: ravenserver.Body8BitMIME},
		{name: "7bit is kept", declared: ravenserver.Body7Bit, has8Bit: false, want: ravenserver.Body7Bit},
		{name: "binarymime is kept", declared: ravenserver.BodyBinaryMIME, has8Bit: false, want: ravenserver.BodyBinaryMIME},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.want, EffectiveBodyType(test.declared, test.has8Bit))
		})
	}
}
