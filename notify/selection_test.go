// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSelects(t *testing.T) {
	assert.True(t, Selects([]string{AllKinds}, KindFault))
	assert.True(t, Selects([]string{AllKinds}, "a-kind-added-later"))
	assert.True(t, Selects([]string{KindAccepted, KindAttempt}, KindAttempt))
	assert.False(t, Selects([]string{KindAccepted}, KindAttempt))
	assert.False(t, Selects(nil, KindAccepted))
}
