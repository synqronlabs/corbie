// Package mailbody classifies the raw bytes of an accepted SMTP message body.
package mailbody

import (
	"io"

	ravenserver "github.com/synqronlabs/raven/server"
)

// Writer forwards bytes to an underlying writer while recording whether any
// byte has the high bit set. It lets a spool copy decide the message body type
// without a second pass over the body.
type Writer struct {
	dst     io.Writer
	has8Bit bool
}

// NewWriter returns a Writer that forwards to dst.
func NewWriter(dst io.Writer) *Writer {
	return &Writer{dst: dst}
}

// Write forwards p to the underlying writer and records whether p contains a
// byte above 0x7F.
func (w *Writer) Write(p []byte) (int, error) {
	if !w.has8Bit {
		for _, b := range p {
			if b > 0x7F {
				w.has8Bit = true
				break
			}
		}
	}
	return w.dst.Write(p)
}

// Has8Bit reports whether any byte written to the Writer had the high bit set.
func (w *Writer) Has8Bit() bool {
	return w.has8Bit
}

// EffectiveBodyType returns the body type an accepted message actually
// requires. A client may declare BODY=8BITMIME for a 7-bit body: the Go
// standard library's net/smtp adds that parameter for every message whenever
// the listener advertises 8BITMIME. A declared 8BITMIME body with no 8-bit byte
// is therefore downgraded to 7BIT, keeping the message deliverable to a
// destination MX that does not offer 8BITMIME without weakening a genuine 8-bit
// body. 7BIT and BINARYMIME are returned unchanged.
func EffectiveBodyType(declared ravenserver.BodyType, has8Bit bool) ravenserver.BodyType {
	if declared == ravenserver.Body8BitMIME && !has8Bit {
		return ravenserver.Body7Bit
	}
	return declared
}
