// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package bus

import (
	"errors"
	"fmt"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
)

func TestIsDuplicateMessageConflict(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "nil",
			err:  nil,
			want: false,
		},
		{
			name: "duplicate message in process",
			err:  &jetstream.APIError{Code: 409, ErrorCode: 10158, Description: "duplicate message id is in process"},
			want: true,
		},
		{
			name: "wrapped duplicate message in process",
			err:  fmt.Errorf("messaging: publish %q: %w", "mail.events.v1", &jetstream.APIError{Code: 409, ErrorCode: 10158}),
			want: true,
		},
		{
			name: "other jetstream api error",
			err:  &jetstream.APIError{Code: 500, ErrorCode: 10077, Description: "resource limits exceeded"},
			want: false,
		},
		{
			name: "non api error",
			err:  errors.New("nats: connection closed"),
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, IsDuplicateMessageConflict(tt.err))
		})
	}
}
