// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package relay

import (
	"errors"
	"strings"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
)

// validationFields returns a validation error's field pointers, failing the test for any other kind
// of error.
func validationFields(t *testing.T, err error) map[string]string {
	t.Helper()
	var invalid *api.ValidationError
	require.ErrorAs(t, err, &invalid, "a bad value is a 422 validation error")
	fields := make(map[string]string, len(invalid.Fields))
	for _, field := range invalid.Fields {
		fields[field.Pointer] = field.Detail
	}
	return fields
}

// validCreateInput is a relay that passes every check.
func validCreateInput() CreateInput {
	return CreateInput{
		RelayRef: "provider-primary", DisplayName: "Primary relay", Host: "smtp.provider.example",
		Port: 587, Username: "workspace-1", Password: "correct horse",
	}
}

// normalizeInput runs only the validation a create does, without a store.
func normalizeInput(in CreateInput) error {
	_, err := normalizeConnection(in.DisplayName, in.Host, in.Port, in.Username, in.Password)
	return err
}

func TestNormalizeConnectionAcceptsAValidRelay(t *testing.T) {
	in := validCreateInput()

	conn, err := normalizeConnection(in.DisplayName, in.Host, in.Port, in.Username, in.Password)
	secret := conn.secret

	require.NoError(t, err)
	assert.Equal(t, "Primary relay", conn.displayName)
	assert.Equal(t, "smtp.provider.example", secret.Host)
	assert.Equal(t, 587, secret.Port)
	assert.Equal(t, "workspace-1", secret.Username)
	assert.Equal(t, "correct horse", secret.Password)
}

func TestNormalizeConnectionRejectsABlankDisplayName(t *testing.T) {
	in := validCreateInput()
	in.DisplayName = " "

	err := normalizeInput(in)

	assert.Equal(t, "display_name is required", validationFields(t, err)["/display_name"])
}

func TestNormalizeConnectionRejectsABlankHost(t *testing.T) {
	in := validCreateInput()
	in.Host = "\t"

	err := normalizeInput(in)

	assert.Equal(t, "host is required", validationFields(t, err)["/host"])
}

func TestNormalizeConnectionRejectsAnOutOfRangePort(t *testing.T) {
	for _, port := range []int{0, -1, 65536} {
		in := validCreateInput()
		in.Port = port

		err := normalizeInput(in)

		assert.Equal(t, "port must be between 1 and 65535", validationFields(t, err)["/port"], "port %d", port)
	}
}

func TestNormalizeConnectionRejectsABlankUsernameOrPassword(t *testing.T) {
	noUser := validCreateInput()
	noUser.Username = " "
	err := normalizeInput(noUser)
	assert.Equal(t, "username is required", validationFields(t, err)["/username"])

	noPassword := validCreateInput()
	noPassword.Password = ""
	err = normalizeInput(noPassword)
	assert.Equal(t, "password is required", validationFields(t, err)["/password"])
}

func TestNormalizeConnectionKeepsCredentialsVerbatimAndTrimsTheHost(t *testing.T) {
	in := validCreateInput()
	in.Host = "  smtp.provider.example  "
	in.Username = " user "
	in.Password = " pass "

	conn, err := normalizeConnection(in.DisplayName, in.Host, in.Port, in.Username, in.Password)
	secret := conn.secret

	require.NoError(t, err)
	assert.Equal(t, "smtp.provider.example", secret.Host, "a host is trimmed")
	assert.Equal(t, " user ", secret.Username, "a credential may begin or end with a space")
	assert.Equal(t, " pass ", secret.Password)
}

// TestNormalizeConnectionKeepsTheConfigurationAsWritten is what a read returns: every value byte
// for byte, and of the password only its length in code points.
func TestNormalizeConnectionKeepsTheConfigurationAsWritten(t *testing.T) {
	in := validCreateInput()
	in.Host = "  SMTP.Provider.example  "
	in.Username = " user "
	in.Password = "pässwörd"

	conn, err := normalizeConnection(in.DisplayName, in.Host, in.Port, in.Username, in.Password)

	require.NoError(t, err)
	assert.Equal(t, Config{Host: "  SMTP.Provider.example  ", Port: 587, Username: " user ", PasswordLength: 8}, conn.config)
	assert.Equal(t, "SMTP.Provider.example", conn.secret.Host, "the edge agents connect with the trimmed host")
}

func TestIsConstraintTellsTheRelaysConstraintsApart(t *testing.T) {
	duplicate := constraintError(constraintRefUnique)

	assert.True(t, isConstraint(duplicate, constraintRefUnique))
	assert.False(t, isConstraint(duplicate, constraintReferenced))
	assert.False(t, isConstraint(errors.New("boom"), constraintRefUnique))
}

func TestSecretPathNamesOneVersionUnderTheWorkspaceAndRelay(t *testing.T) {
	tenantID, relayID, versionID := uuid.New(), uuid.New(), uuid.New()

	path := secretPath(tenantID, relayID, versionID)

	assert.True(t, strings.HasPrefix(path, "tenants/"+tenantID.String()+"/"), "credentials are tenant-scoped")
	assert.Contains(t, path, "/resources/smtp-relays/"+relayID.String()+"/versions/"+versionID.String())
}
