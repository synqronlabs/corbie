// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package objectkey

import (
	"strings"
	"testing"
	"time"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSpoolKeyIsTenantDayAndMessage(t *testing.T) {
	tenant := uuid.MustParse("0196f0a8-6e0b-7c3a-9f43-2b1f3c4d5e6f")
	message := uuid.MustParse("0196f0a8-6e0b-7c3a-9f43-2b1f3c4d5e70")
	// A message accepted late on the 1st in UTC+5:30 is still the 1st in UTC.
	accepted := time.Date(2026, 12, 1, 23, 0, 0, 0, time.FixedZone("IST", 5*3600+1800))

	key := SpoolKey(tenant, accepted, message)

	assert.Equal(t, tenant.String()+"/2026-12-01/"+message.String(), key)
	require.NoError(t, ValidateSpoolKey(key))
}

func TestSpoolKeyTenantNamesTheWorkspace(t *testing.T) {
	tenant := uuid.MustParse("0196f0a8-6e0b-7c3a-9f43-2b1f3c4d5e6f")
	got, err := SpoolKeyTenant(SpoolKey(tenant, time.Now(), uuid.New()))
	require.NoError(t, err)
	assert.Equal(t, tenant, got)

	_, err = SpoolKeyTenant("../" + tenant.String() + "/2026-12-01/x")
	require.Error(t, err)
}

func TestValidateSpoolKeyRejectsAnyOtherShape(t *testing.T) {
	tenant := uuid.MustParse("0196f0a8-6e0b-7c3a-9f43-2b1f3c4d5e6f").String()
	message := uuid.MustParse("0196f0a8-6e0b-7c3a-9f43-2b1f3c4d5e70").String()
	for name, key := range map[string]string{
		"empty":             "",
		"two segments":      tenant + "/" + message,
		"four segments":     tenant + "/2026-12-01/" + message + "/x",
		"path traversal":    tenant + "/../" + message,
		"uppercase uuid":    strings.ToUpper(tenant) + "/2026-12-01/" + message,
		"nil tenant":        uuid.Nil().String() + "/2026-12-01/" + message,
		"not a uuid":        "acme/2026-12-01/" + message,
		"not a day":         tenant + "/2026-13-01/" + message,
		"short day":         tenant + "/2026-1-1/" + message,
		"leading slash":     "/" + tenant + "/2026-12-01/" + message,
		"request-like name": tenant + "/2026-12-01/message.eml",
	} {
		t.Run(name, func(t *testing.T) {
			assert.Error(t, ValidateSpoolKey(key))
		})
	}
}
