// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package actionvalidation

import (
	"fmt"
	"reflect"
	"sort"
)

// ListenerType identifies the listener context in which a routing action may run.
type ListenerType string

const (
	// ListenerSubmission identifies authenticated outbound SMTP listeners.
	ListenerSubmission ListenerType = "submission"
	// ListenerMTA identifies public inbound SMTP listeners.
	ListenerMTA ListenerType = "mta"
)

const (
	// ActionDeliverDedicated routes delivery through a specific dedicated pool.
	ActionDeliverDedicated = "DELIVER_DEDICATED"
	// ActionDeliver selects an eligible shared delivery pool.
	ActionDeliver = "DELIVER"
	// ActionSmarthostRelay sends mail through a configured smarthost.
	ActionSmarthostRelay = "SMARTHOST_RELAY"
	// ActionRelay forwards inbound mail through a configured SMTP relay.
	ActionRelay = "RELAY"
	// ActionDrop terminates processing without delivery.
	ActionDrop = "DROP"
	// ActionReject terminates processing with an SMTP rejection.
	ActionReject = "REJECT"
	// ActionModifyHeader applies validated message-header operations.
	ActionModifyHeader = "MODIFY_HEADER"
	// ActionAddRecipient adds envelope recipients before terminal routing.
	ActionAddRecipient = "ADD_RECIPIENT"
	// ActionDefer terminates processing with a temporary SMTP failure.
	ActionDefer = "DEFER"
	// ActionSMTPForward forwards inbound mail to an SMTP destination.
	ActionSMTPForward = "SMTP_FORWARD"
	// ActionS3Store archives the message in tenant-configured object storage.
	ActionS3Store = "S3_STORE"
	// ActionAutoReply sends a rendered automatic reply.
	ActionAutoReply = "AUTO_REPLY"
)

// Action describes the shared routing contract for one action name.
type Action struct {
	// Name is the stable action identifier carried by egress tasks.
	Name string
	// Terminal indicates that evaluation stops after this action.
	Terminal bool
	// PayloadType is the Go type decoded from the action's JSON payload.
	PayloadType reflect.Type
	// ApplicableTo lists listener types allowed to use this action.
	ApplicableTo []ListenerType
}

var actionRegistry = map[string]Action{
	ActionDeliverDedicated: {Name: ActionDeliverDedicated, Terminal: true, PayloadType: reflect.TypeOf(DeliverDedicatedPayload{}), ApplicableTo: []ListenerType{ListenerSubmission}},
	ActionDeliver:          {Name: ActionDeliver, Terminal: true, PayloadType: reflect.TypeOf(DeliverPayload{}), ApplicableTo: []ListenerType{ListenerSubmission}},
	ActionSmarthostRelay:   {Name: ActionSmarthostRelay, Terminal: true, PayloadType: reflect.TypeOf(SmarthostRelayPayload{}), ApplicableTo: []ListenerType{ListenerSubmission}},
	ActionRelay:            {Name: ActionRelay, Terminal: true, PayloadType: reflect.TypeOf(SMTPRelayPayload{}), ApplicableTo: []ListenerType{ListenerMTA}},
	ActionDrop:             {Name: ActionDrop, Terminal: true, PayloadType: reflect.TypeOf(DropPayload{}), ApplicableTo: []ListenerType{ListenerSubmission, ListenerMTA}},
	ActionReject:           {Name: ActionReject, Terminal: true, PayloadType: reflect.TypeOf(RejectPayload{}), ApplicableTo: []ListenerType{ListenerSubmission, ListenerMTA}},
	ActionModifyHeader:     {Name: ActionModifyHeader, PayloadType: reflect.TypeOf(ModifyHeaderPayload{}), ApplicableTo: []ListenerType{ListenerSubmission}},
	ActionAddRecipient:     {Name: ActionAddRecipient, PayloadType: reflect.TypeOf(AddRecipientPayload{}), ApplicableTo: []ListenerType{ListenerSubmission}},
	ActionDefer:            {Name: ActionDefer, Terminal: true, PayloadType: reflect.TypeOf(RejectPayload{}), ApplicableTo: []ListenerType{ListenerSubmission, ListenerMTA}},
	ActionSMTPForward:      {Name: ActionSMTPForward, PayloadType: reflect.TypeOf(SMTPForwardPayload{}), ApplicableTo: []ListenerType{ListenerMTA}},
	ActionS3Store:          {Name: ActionS3Store, PayloadType: reflect.TypeOf(S3StorePayload{}), ApplicableTo: []ListenerType{ListenerMTA}},
	ActionAutoReply:        {Name: ActionAutoReply, Terminal: true, PayloadType: reflect.TypeOf(AutoReplyPayload{}), ApplicableTo: []ListenerType{ListenerMTA}},
}

// Lookup returns metadata for a registered action. The returned listener slice is detached from the registry.
func Lookup(name string) (Action, bool) {
	action, ok := actionRegistry[name]
	if !ok {
		return Action{}, false
	}
	action.ApplicableTo = append([]ListenerType(nil), action.ApplicableTo...)
	return action, true
}

// Actions returns all registered actions in stable name order.
func Actions() []Action {
	actions := make([]Action, 0, len(actionRegistry))
	for _, action := range actionRegistry {
		action.ApplicableTo = append([]ListenerType(nil), action.ApplicableTo...)
		actions = append(actions, action)
	}
	// Registry ordering is part of the returned API's determinism.
	sort.Slice(actions, func(i, j int) bool { return actions[i].Name < actions[j].Name })
	return actions
}

// Supports reports whether the named action is applicable to a listener and matches terminality when terminalOnly is true.
func Supports(listener ListenerType, name string, terminalOnly bool) bool {
	action, ok := actionRegistry[name]
	if !ok || (terminalOnly && !action.Terminal) {
		return false
	}
	for _, applicable := range action.ApplicableTo {
		if applicable == listener {
			return true
		}
	}
	return false
}

// DecodePayload decodes raw JSON into T and fails when T is not the payload type
// registered for the named action. Callers pass the action name they are
// handling, so a registry entry and its decoder cannot drift apart unnoticed.
// Prefer this over decoding an action payload by type alone.
func DecodePayload[T any](name string, raw []byte) (T, error) {
	var value T
	action, ok := actionRegistry[name]
	if !ok {
		return value, fmt.Errorf("decode action %q: unknown action", name)
	}
	if registered, actual := action.PayloadType, reflect.TypeOf(value); registered != actual {
		return value, fmt.Errorf(
			"decode action %q: payload type %s does not match the registered %s",
			name, actual, registered,
		)
	}
	return decode[T](raw)
}
