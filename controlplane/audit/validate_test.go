package audit

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/identity"
)

func ptr[T any](value T) *T { return &value }

func TestAuditFilterValidation(t *testing.T) {
	early := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	late := early.Add(time.Hour)
	longText := strings.Repeat("x", maxAuditText+1)

	tests := []struct {
		name    string
		filter  Filter
		wantErr error
	}{
		{name: "empty"},
		{name: "search", filter: Filter{Search: ptr("Example")}},
		{name: "short search", filter: Filter{Search: ptr("ab")}, wantErr: ErrInvalidQuery},
		{name: "long search", filter: Filter{Search: ptr(strings.Repeat("x", maxSearchQuery+1))}, wantErr: ErrInvalidQuery},
		{name: "actor kind", filter: Filter{ActorKind: ptr("machine")}},
		{name: "unknown actor kind", filter: Filter{ActorKind: ptr("robot")}, wantErr: ErrInvalidFilter},
		{name: "actor id", filter: Filter{ActorID: ptr("user:6f0f")}},
		{name: "long actor id", filter: Filter{ActorID: &longText}, wantErr: ErrInvalidFilter},
		{name: "long action", filter: Filter{Action: &longText}, wantErr: ErrInvalidFilter},
		{name: "long resource type", filter: Filter{ResourceType: &longText}, wantErr: ErrInvalidFilter},
		{name: "status", filter: Filter{Status: ptr(auditFailure)}},
		{name: "unknown status", filter: Filter{Status: ptr("maybe")}, wantErr: ErrInvalidFilter},
		{name: "time range", filter: Filter{CreatedFrom: &early, CreatedTo: &late}},
		{name: "reversed time range", filter: Filter{CreatedFrom: &late, CreatedTo: &early}, wantErr: ErrInvalidTimeRange},
		{name: "empty time range", filter: Filter{CreatedFrom: &early, CreatedTo: &early}, wantErr: ErrInvalidTimeRange},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			validated, err := test.filter.validated()
			if test.wantErr != nil {
				require.ErrorIs(t, err, test.wantErr)
				return
			}
			require.NoError(t, err)
			if test.name == "search" {
				require.NotNil(t, validated.search)
				assert.Equal(t, "%example%", *validated.search)
			}
		})
	}
}

func TestAuditFilterActivity(t *testing.T) {
	early := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)

	empty, err := Filter{}.validated()
	require.NoError(t, err)
	assert.False(t, empty.active(), "a blank filter does not narrow the list")

	blankSearch, err := Filter{Search: ptr("   ")}.validated()
	require.NoError(t, err)
	assert.False(t, blankSearch.active(), "a blank q is no filter")

	filtered, err := Filter{CreatedFrom: &early}.validated()
	require.NoError(t, err)
	assert.True(t, filtered.active())
}

func TestSearchQueryBounds(t *testing.T) {
	tests := []struct {
		name    string
		query   string
		want    string
		wantErr bool
	}{
		{name: "blank", query: "   ", wantErr: true},
		{name: "below the minimum", query: "ab", wantErr: true},
		{name: "at the minimum", query: "abc", want: "abc"},
		{name: "trimmed and kept", query: "  example  ", want: "example"},
		{name: "at the maximum", query: strings.Repeat("x", maxSearchQuery), want: strings.Repeat("x", maxSearchQuery)},
		{name: "above the maximum", query: strings.Repeat("x", maxSearchQuery+1), wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := searchQuery(test.query)
			if test.wantErr {
				require.ErrorIs(t, err, ErrInvalidQuery)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, test.want, got)
		})
	}
}

func TestSearchTypesAllowList(t *testing.T) {
	allSupported := []string{
		"auto_reply_template", "domain", "inbound_route", "listener", "listener_credential",
		"recipient_set", "smtp_relay", "storage_integration", "suppression", "webhook_endpoint",
	}
	owner := identity.Principal{Scopes: identity.Scopes(identity.RoleOwner)}
	operator := identity.Principal{Scopes: identity.Scopes(identity.RoleOperator)}
	listenersOnly := identity.Principal{Scopes: []string{"listeners.read"}}
	administrator := identity.Principal{PlatformAdmin: true, Scopes: identity.Scopes(identity.RoleAdmin)}

	tests := []struct {
		name      string
		principal identity.Principal
		requested []string
		want      []string
		wantErr   error
	}{
		{name: "owner sees every supported type", principal: owner, want: allSupported},
		{name: "operator sees every supported type", principal: operator, want: allSupported},
		{name: "platform administrator sees every supported type", principal: administrator, want: allSupported},
		{name: "one scope sees its type", principal: listenersOnly, want: []string{"listener"}},
		{name: "unreadable requested types are omitted", principal: listenersOnly, requested: []string{"domain"}, want: []string{}},
		{name: "requested types are narrowed and sorted", principal: operator,
			requested: []string{"suppression", "domain"}, want: []string{"domain", "suppression"}},
		{name: "requested types are normalized", principal: owner,
			requested: []string{" DOMAIN "}, want: []string{"domain"}},
		{name: "identity providers are never searchable", principal: administrator,
			requested: []string{"identity_provider"}, want: []string{}},
		{name: "unknown type is refused", principal: owner, requested: []string{"mailbox"}, wantErr: ErrUnsupportedResourceType},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := searchTypes(test.principal, test.requested)
			if test.wantErr != nil {
				require.ErrorIs(t, err, test.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, test.want, got)
		})
	}
}
