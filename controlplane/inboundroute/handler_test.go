package inboundroute

import (
	"context"
	"log/slog"
	"testing"
	"time"
	stduuid "uuid"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	db "corbie.sh/store/postgres/gen"
)

// problemCarrier is a failure response that carries the problem it answers with.
type problemCarrier interface {
	GetResponse() gen.Problem
}

func testErrors(t *testing.T) *api.Errors {
	t.Helper()
	errs, err := api.NewErrors(slog.New(slog.DiscardHandler), Errors)
	require.NoError(t, err)
	return errs
}

// TestInboundRouteToAPIMarksPerRecordVerification is ported from mxRaven's
// v2_inbound_routes_mapping_test.go.
func TestInboundRouteToAPIMarksPerRecordVerification(t *testing.T) {
	handler := NewHandler(newTestService(t, &fakeStore{}), nil)
	route := db.InboundRoute{
		DomainName: "example.test", InboundVerificationToken: "token-123",
		InboundTxtVerified: true, InboundMxVerified: false,
		InboundVerificationStatus: "pending",
	}

	out := handler.toAPI(route)

	require.Len(t, out.RequiredCustomerRecords, 2)
	txt := out.RequiredCustomerRecords[0]
	assert.Equal(t, gen.DNSInstructionRecordTypeTXT, txt.Type)
	assert.Equal(t, "_corbie-inbound.example.test", txt.Name)
	assert.Equal(t, "corbie-inbound=token-123", txt.Value)
	txtVerified, ok := txt.Verified.Get()
	require.True(t, ok)
	assert.True(t, txtVerified)

	mx := out.RequiredCustomerRecords[1]
	assert.Equal(t, gen.DNSInstructionRecordTypeMX, mx.Type)
	assert.Equal(t, "example.test", mx.Name)
	assert.Equal(t, "mx.corbie.test", mx.Value)
	mxVerified, ok := mx.Verified.Get()
	require.True(t, ok)
	assert.False(t, mxVerified)
}

func TestInboundRouteToAPIMapsTheStoredRow(t *testing.T) {
	checkedAt := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	verified := true
	route := db.InboundRoute{
		ID: uuid.New(), TenantID: uuid.New(), MtaListenerID: uuid.New(),
		DomainName: "example.test", IsVerified: &verified, InboundVerificationToken: "inb-vtoken",
		InboundVerificationStatus: "verified", InboundTxtVerified: true, InboundMxVerified: true,
		InboundDnsLastCheckedAt: pgtype.Timestamptz{Time: checkedAt, Valid: true},
	}

	out := NewHandler(newTestService(t, &fakeStore{}), nil).toAPI(route)

	assert.Equal(t, stduuid.UUID(route.ID), out.ID)
	assert.Equal(t, stduuid.UUID(route.TenantID), out.TenantID)
	assert.Equal(t, stduuid.UUID(route.MtaListenerID), out.MtaListenerID)
	assert.True(t, out.IsVerified)
	assert.Equal(t, gen.InboundRouteVerificationStatusVerified, out.VerificationStatus)
	assert.Equal(t, "inb-vtoken", out.VerificationToken)
	got, ok := out.DNSLastCheckedAt.Get()
	require.True(t, ok)
	assert.Equal(t, checkedAt, got)
}

func TestInboundRouteToAPINullsAnUncheckedRoute(t *testing.T) {
	out := NewHandler(newTestService(t, &fakeStore{}), nil).toAPI(db.InboundRoute{DomainName: "example.test"})
	assert.True(t, out.DNSLastCheckedAt.IsNull(), "a route no scheduler has checked answers null, not a zero time")
}

func TestListFilterNormalizesTheDomainName(t *testing.T) {
	params := gen.ListInboundRoutesParams{}
	params.DomainName = gen.NewOptString("  Inbound.Example.TEST. ")
	filter, err := listFilter(params)
	require.NoError(t, err)
	require.NotNil(t, filter.DomainName)
	assert.Equal(t, "inbound.example.test", *filter.DomainName)

	params.DomainName = gen.NewOptString("localhost")
	_, err = listFilter(params)
	require.ErrorIs(t, err, ErrInvalidDomainFilter)
}

func TestListFilterCarriesTheListenerAndVerificationFilters(t *testing.T) {
	listenerID := uuid.New()
	params := gen.ListInboundRoutesParams{}
	params.MtaListenerID = gen.NewOptUUID(stduuid.UUID(listenerID))
	params.IsVerified = gen.NewOptBool(false)
	params.Q = gen.NewOptString("inbound")

	filter, err := listFilter(params)
	require.NoError(t, err)
	require.NotNil(t, filter.MTAListenerID)
	assert.Equal(t, listenerID, *filter.MTAListenerID)
	require.NotNil(t, filter.IsVerified)
	assert.False(t, *filter.IsVerified)
	require.NotNil(t, filter.Search)
	assert.Equal(t, "inbound", *filter.Search)
}

func TestCreateErrorMappingsFitTheContract(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"route missing", ErrNotFound, 404, "inbound_route_not_found"},
		{"route exists", ErrAlreadyExists, 409, "inbound_route_already_exists"},
		{"listener missing", ErrListenerNotFound, 404, "listener_not_found"},
		{"listener not mta", ErrNotMTAListener, 422, "validation_failed"},
		{"domain not owned", ErrDomainNotFound, 404, "domain_not_found"},
		{"domain claimed", ErrDomainAlreadyClaimed, 409, "domain_already_claimed"},
		{"domain quota", ErrDomainQuotaExceeded, 429, "domain_quota_exceeded"},
		{"route quota", ErrQuotaExceeded, 429, "inbound_route_quota_exceeded"},
		{"challenge", ErrTokenFailed, 500, "inbound_route_token_failed"},
	}
	errs := testErrors(t)
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			res := api.Fail[gen.CreateInboundRouteRes](context.Background(), errs, test.err)
			carrier, ok := res.(problemCarrier)
			require.True(t, ok, "createInboundRoute declares the problem's status")
			assert.Equal(t, test.status, carrier.GetResponse().Status)
			assert.Equal(t, test.code, carrier.GetResponse().Code)
		})
	}
}

func TestListFilterErrorIsAnsweredAsABadRequest(t *testing.T) {
	res := api.Fail[gen.ListInboundRoutesRes](context.Background(), testErrors(t), ErrInvalidDomainFilter)
	carrier, ok := res.(problemCarrier)
	require.True(t, ok, "listInboundRoutes declares 400")
	assert.Equal(t, 400, carrier.GetResponse().Status)
	assert.Equal(t, "invalid_request", carrier.GetResponse().Code)
}

func TestNewServiceRequiresTheInboundHost(t *testing.T) {
	_, err := NewService(Options{Store: &fakeStore{}, Tx: errTx{}})
	require.Error(t, err)
}
