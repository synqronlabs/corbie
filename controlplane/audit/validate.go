package audit

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgtype"

	"corbie.sh/controlplane/api"
	"corbie.sh/identity"
)

const (
	// The contract's q bounds for resource search, where a query is required.
	minSearchQuery = 3
	maxSearchQuery = 200
	// maxAuditText bounds the audit list's actor, action, and resource type filters.
	maxAuditText = 200
	// The audit statuses the contract allows.
	auditSuccess = "success"
	auditFailure = "failure"
)

// auditFilter is a validated audit log filter. A nil field does not filter, and search holds the
// LIKE pattern built from q.
type auditFilter struct {
	search       *string
	actorKind    *string
	actorID      *string
	action       *string
	resourceType *string
	status       *string
	createdFrom  pgtype.Timestamptz
	createdTo    pgtype.Timestamptz
}

// active reports whether the filter narrows the list.
func (f auditFilter) active() bool {
	return f.search != nil || f.actorKind != nil || f.actorID != nil || f.action != nil ||
		f.resourceType != nil || f.status != nil || f.createdFrom.Valid || f.createdTo.Valid
}

// validated converts a request's filter into the parameters the list queries take, refusing a
// value outside the contract.
func (f Filter) validated() (auditFilter, error) {
	search, err := auditSearchPattern(f.Search)
	if err != nil {
		return auditFilter{}, err
	}
	actorKind, err := optionalEnum(f.ActorKind, identity.AuditHuman, identity.AuditMachine, identity.AuditSystem)
	if err != nil {
		return auditFilter{}, err
	}
	actorID, err := optionalText(f.ActorID)
	if err != nil {
		return auditFilter{}, err
	}
	action, err := optionalText(f.Action)
	if err != nil {
		return auditFilter{}, err
	}
	resourceType, err := optionalText(f.ResourceType)
	if err != nil {
		return auditFilter{}, err
	}
	status, err := optionalEnum(f.Status, auditSuccess, auditFailure)
	if err != nil {
		return auditFilter{}, err
	}
	if err := api.TimeRange("created_from", f.CreatedFrom, "created_to", f.CreatedTo); err != nil {
		return auditFilter{}, ErrInvalidTimeRange
	}
	return auditFilter{
		search:       search,
		actorKind:    actorKind,
		actorID:      actorID,
		action:       action,
		resourceType: resourceType,
		status:       status,
		createdFrom:  api.PgTimestamp(f.CreatedFrom),
		createdTo:    api.PgTimestamp(f.CreatedTo),
	}, nil
}

// auditSearchPattern turns an optional q into the LIKE pattern the audit list takes. A blank q is
// no filter.
func auditSearchPattern(value *string) (*string, error) {
	pattern, err := api.SearchPattern(deref(value))
	if err != nil {
		return nil, ErrInvalidQuery
	}
	return pattern, nil
}

// optionalEnum trims an optional query value and requires it to be one of allowed. A nil value is
// no filter.
func optionalEnum(value *string, allowed ...string) (*string, error) {
	if value == nil {
		return nil, nil
	}
	trimmed := strings.TrimSpace(*value)
	if !slices.Contains(allowed, trimmed) {
		return nil, ErrInvalidFilter
	}
	return &trimmed, nil
}

// optionalText trims an optional text filter and bounds its length. A nil or blank value is no
// filter.
func optionalText(value *string) (*string, error) {
	if value == nil {
		return nil, nil
	}
	trimmed := strings.TrimSpace(*value)
	if trimmed == "" {
		return nil, nil
	}
	if utf8.RuneCountInString(trimmed) > maxAuditText {
		return nil, ErrInvalidFilter
	}
	return &trimmed, nil
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// searchScope is one resource type resource search can return and the scope a caller needs to see
// it.
type searchScope struct {
	resourceType string
	scope        string
}

// searchScopes is the contract's searchable types with the scope each needs, in the contract's
// order. identity_provider is in the contract's enum but core stores no identity providers, so no
// scope grants it: every search omits it.
var searchScopes = []searchScope{
	{resourceType: "domain", scope: "domains.read"},
	{resourceType: "inbound_route", scope: "domains.read"},
	{resourceType: "listener", scope: "listeners.read"},
	{resourceType: "listener_credential", scope: "listener_credentials.read"},
	{resourceType: "smtp_relay", scope: "smtp_relays.read"},
	{resourceType: "storage_integration", scope: "storage_integrations.read"},
	{resourceType: "webhook_endpoint", scope: "webhook_endpoints.read"},
	{resourceType: "identity_provider", scope: ""},
	{resourceType: "auto_reply_template", scope: "auto_reply_templates.read"},
	{resourceType: "recipient_set", scope: "tenant.read"},
	{resourceType: "suppression", scope: "tenant.read"},
}

// searchTypes is the sorted allow-list of types a search runs over: the requested types, or every
// known type when none are named, narrowed to what the principal may read. An unsupported type is
// a validation error; a type the principal may not read is omitted.
func searchTypes(p identity.Principal, requested []string) ([]string, error) {
	wanted, err := wantedTypes(requested)
	if err != nil {
		return nil, err
	}
	types := make([]string, 0, len(wanted))
	for _, item := range searchScopes {
		if wanted[item.resourceType] && maySearch(p, item.scope) {
			types = append(types, item.resourceType)
		}
	}
	slices.Sort(types)
	return types, nil
}

// wantedTypes is the set of types a request names, or every known type when it names none.
func wantedTypes(requested []string) (map[string]bool, error) {
	wanted := make(map[string]bool, len(searchScopes))
	if len(requested) == 0 {
		for _, item := range searchScopes {
			wanted[item.resourceType] = true
		}
		return wanted, nil
	}
	known := make(map[string]struct{}, len(searchScopes))
	for _, item := range searchScopes {
		known[item.resourceType] = struct{}{}
	}
	for _, value := range requested {
		resourceType := strings.ToLower(strings.TrimSpace(value))
		if _, ok := known[resourceType]; !ok {
			return nil, fmt.Errorf("%w: %q", ErrUnsupportedResourceType, resourceType)
		}
		wanted[resourceType] = true
	}
	return wanted, nil
}

// maySearch reports whether the principal may see a type that needs scope. A type with no scope,
// one core does not store, is never searchable.
func maySearch(p identity.Principal, scope string) bool {
	return scope != "" && (p.PlatformAdmin || slices.Contains(p.Scopes, scope))
}

// searchQuery trims a resource search's q and requires it to be inside the contract's bounds.
func searchQuery(q string) (string, error) {
	query := strings.TrimSpace(q)
	if n := utf8.RuneCountInString(query); n < minSearchQuery || n > maxSearchQuery {
		return "", ErrInvalidQuery
	}
	return query, nil
}
