// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package actionvalidation

import (
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDecodeRejectsUnknownFields(t *testing.T) {
	_, err := decode[RejectPayload]([]byte(`{"message":"blocked","extra":true}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown field")
}

func TestDecodeRejectsMultipleObjects(t *testing.T) {
	_, err := decode[RejectPayload]([]byte(`{} {}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "payload must contain a single JSON object")
}

func TestDecodeRejectsNonObjectPayloads(t *testing.T) {
	for _, raw := range []string{"null", `[]`, `"value"`} {
		_, err := ObjectPayload([]byte(raw))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "JSON object")
	}
}

func TestDefaultObjectPayloadUsesEmptyObject(t *testing.T) {
	assert.Equal(t, []byte(`{}`), DefaultObjectPayload(nil))
	assert.Equal(t, []byte(`{}`), DefaultObjectPayload([]byte("   \n\t  ")))
	assert.JSONEq(t, `{"message":"blocked"}`, string(DefaultObjectPayload([]byte(`{"message":"blocked"}`))))
}

func TestValidateDeliverDedicatedPayload(t *testing.T) {
	poolID := uuid.New()
	parsedPoolID, err := ValidateDeliverDedicatedPayload(DeliverDedicatedPayload{PoolID: poolID.String()})
	require.NoError(t, err)
	assert.Equal(t, poolID, parsedPoolID)

	_, err = ValidateDeliverDedicatedPayload(DeliverDedicatedPayload{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "pool_id is required")
}

func TestValidateRelayPayloadOptionalPool(t *testing.T) {
	poolID := uuid.New()

	relayRef, parsedPoolID, err := ValidateSmarthostRelayPayload(SmarthostRelayPayload{RelayRef: " default "})
	require.NoError(t, err)
	assert.Equal(t, "default", relayRef)
	assert.Equal(t, uuid.Nil(), parsedPoolID)

	relayRef, parsedPoolID, err = ValidateSMTPRelayPayload(SMTPRelayPayload{RelayRef: "internal", PoolID: poolID.String()})
	require.NoError(t, err)
	assert.Equal(t, "internal", relayRef)
	assert.Equal(t, poolID, parsedPoolID)

	_, _, err = ValidateSMTPRelayPayload(SMTPRelayPayload{RelayRef: "internal", PoolID: "not-a-uuid"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "pool_id must be a valid UUID")

	_, _, err = ValidateSmarthostRelayPayload(SmarthostRelayPayload{PoolID: poolID.String()})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "relay_ref is required")
}

func TestValidateModifyHeaderPayload(t *testing.T) {
	err := ValidateModifyHeaderPayload(ModifyHeaderPayload{
		Operations: []ModifyHeaderOperation{{Op: "set", Header: "X-Test", Value: "value"}},
	})
	require.NoError(t, err)

	err = ValidateModifyHeaderPayload(ModifyHeaderPayload{
		Operations: []ModifyHeaderOperation{{Op: "remove", Header: "X-Test", Value: "not-allowed"}},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "value must be omitted")

	err = ValidateModifyHeaderPayload(ModifyHeaderPayload{
		Operations: []ModifyHeaderOperation{{Op: "append", Header: "Return-Path", Value: "<spoof@example.test>"}},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is protected and cannot be modified")

	err = ValidateModifyHeaderPayload(ModifyHeaderPayload{
		Operations: []ModifyHeaderOperation{{Op: "set", Header: "X-Test\r\nInjected", Value: "value"}},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is invalid")

	err = ValidateModifyHeaderPayload(ModifyHeaderPayload{
		Operations: []ModifyHeaderOperation{{Op: "set", Header: "X-Test", Value: "value\r\nInjected: true"}},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must not contain line breaks")
}

func TestValidateAddRecipientPayloadDedupes(t *testing.T) {
	recipients, err := ValidateAddRecipientPayload(AddRecipientPayload{
		Recipients: []string{"Audit <audit@example.test>", "audit@example.test", "archive@example.test"},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"audit@example.test", "archive@example.test"}, recipients)
}

func TestValidateSMTPForwardPayload(t *testing.T) {
	destinationRef, err := ValidateSMTPForwardPayload(SMTPForwardPayload{DestinationRef: " support-inbox "})
	require.NoError(t, err)
	assert.Equal(t, "support-inbox", destinationRef)

	_, err = ValidateSMTPForwardPayload(SMTPForwardPayload{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "destination_ref")
}

func TestValidateRejectPayload(t *testing.T) {
	err := ValidateRejectPayload(RejectPayload{SMTPStatusCode: 554, EnhancedStatusCode: "5.7.23"})
	require.NoError(t, err)

	err = ValidateRejectPayload(RejectPayload{SMTPStatusCode: 450})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "5xx range")
}

func TestActionRegistry(t *testing.T) {
	tests := []struct {
		name     string
		listener ListenerType
		terminal bool
		payload  string
	}{
		{ActionDeliverDedicated, ListenerSubmission, true, "DeliverDedicatedPayload"},
		{ActionDeliver, ListenerSubmission, true, "DeliverPayload"},
		{ActionSmarthostRelay, ListenerSubmission, true, "SmarthostRelayPayload"},
		{ActionRelay, ListenerMTA, true, "SMTPRelayPayload"},
		{ActionDrop, ListenerSubmission, true, "DropPayload"},
		{ActionReject, ListenerMTA, true, "RejectPayload"},
		{ActionModifyHeader, ListenerSubmission, false, "ModifyHeaderPayload"},
		{ActionAddRecipient, ListenerSubmission, false, "AddRecipientPayload"},
		{ActionDefer, ListenerMTA, true, "RejectPayload"},
		{ActionSMTPForward, ListenerMTA, false, "SMTPForwardPayload"},
		{ActionS3Store, ListenerMTA, false, "S3StorePayload"},
		{ActionAutoReply, ListenerMTA, true, "AutoReplyPayload"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			action, ok := Lookup(test.name)
			require.True(t, ok)
			assert.Equal(t, test.name, action.Name)
			assert.Equal(t, test.terminal, action.Terminal)
			assert.Equal(t, test.payload, action.PayloadType.Name())
			assert.True(t, Supports(test.listener, test.name, false))
			assert.Equal(t, test.terminal, Supports(test.listener, test.name, true))
		})
	}

	assert.True(t, Supports(ListenerMTA, ActionDrop, true))
	assert.True(t, Supports(ListenerSubmission, ActionReject, true))
	assert.False(t, Supports(ListenerMTA, ActionDeliver, false))
	assert.False(t, Supports(ListenerSubmission, ActionAutoReply, false))
	assert.False(t, Supports(ListenerSubmission, "UNKNOWN", false))

	actions := Actions()
	require.Len(t, actions, len(tests))
	for index := 1; index < len(actions); index++ {
		assert.Less(t, actions[index-1].Name, actions[index].Name)
	}
	name := actions[0].Name
	actions[0].ApplicableTo[0] = "mutated"
	entry, ok := Lookup(name)
	require.True(t, ok)
	assert.NotEqual(t, ListenerType("mutated"), entry.ApplicableTo[0])
}

func TestDecodePayloadEnforcesRegistryPayloadType(t *testing.T) {
	payload, err := DecodePayload[RejectPayload](ActionReject, []byte(`{"message":"blocked"}`))
	require.NoError(t, err)
	assert.Equal(t, "blocked", payload.Message)

	_, err = DecodePayload[RejectPayload](ActionDrop, []byte(`{}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not match the registered")

	_, err = DecodePayload[DropPayload]("UNKNOWN_ACTION", []byte(`{}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown action")
}

func TestValidateS3StorePayload(t *testing.T) {
	storageRef, key, err := ValidateS3StorePayload(S3StorePayload{StorageRef: " archive ", ObjectKey: "support/2026/message.eml"})
	require.NoError(t, err)
	assert.Equal(t, "archive", storageRef)
	assert.Equal(t, "support/2026/message.eml", key)

	_, _, err = ValidateS3StorePayload(S3StorePayload{ObjectKey: "a.eml"})
	require.ErrorContains(t, err, "storage_ref")

	for _, key := range []string{"", "/absolute.eml", "../escape.eml", "support/message.txt", "a//b.eml"} {
		_, _, err = ValidateS3StorePayload(S3StorePayload{StorageRef: "archive", ObjectKey: key})
		require.Error(t, err, "key %q", key)
	}
}
