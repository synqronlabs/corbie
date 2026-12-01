package routingscript

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"uuid"

	googleuuid "github.com/google/uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

// errNoPrincipal is an operation that reached its handler without the security handler.
var errNoPrincipal = errors.New("routingscript: the operation's principal was not resolved")

// Handler answers the routing-script operations. The composed server embeds it.
type Handler struct {
	svc  *Service
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(svc *Service, errs *api.Errors) *Handler { return &Handler{svc: svc, errs: errs} }

// GetListenerScript returns the listener's published revision and body-access setting.
func (h *Handler) GetListenerScript(ctx context.Context, params gen.GetListenerScriptParams) (gen.GetListenerScriptRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetListenerScriptRes](ctx, h.errs, err), nil
	}
	script, err := h.svc.Get(ctx, t, googleuuid.UUID(params.ListenerID))
	if err != nil {
		return api.Fail[gen.GetListenerScriptRes](ctx, h.errs, err), nil
	}
	response, err := scriptToAPI(script)
	if err != nil {
		return api.Fail[gen.GetListenerScriptRes](ctx, h.errs, err), nil
	}
	return &gen.ListenerScriptHeaders{XTraceID: api.TraceID(ctx), Response: response}, nil
}

// DeleteListenerScript unpublishes the listener's routing script.
func (h *Handler) DeleteListenerScript(ctx context.Context, params gen.DeleteListenerScriptParams) (gen.DeleteListenerScriptRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.DeleteListenerScriptRes](ctx, h.errs, err), nil
	}
	actor, ok := identity.FromContext(ctx)
	if !ok {
		return api.Fail[gen.DeleteListenerScriptRes](ctx, h.errs, errNoPrincipal), nil
	}
	script, err := h.svc.Remove(ctx, t, actor, googleuuid.UUID(params.ListenerID))
	if err != nil {
		return api.Fail[gen.DeleteListenerScriptRes](ctx, h.errs, err), nil
	}
	response, err := scriptToAPI(script)
	if err != nil {
		return api.Fail[gen.DeleteListenerScriptRes](ctx, h.errs, err), nil
	}
	return &gen.ListenerScriptHeaders{XTraceID: api.TraceID(ctx), Response: response}, nil
}

// ListListenerScriptRevisions returns one page of the listener's revisions, newest first.
func (h *Handler) ListListenerScriptRevisions(ctx context.Context, params gen.ListListenerScriptRevisionsParams) (gen.ListListenerScriptRevisionsRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ListListenerScriptRevisionsRes](ctx, h.errs, err), nil
	}
	listenerID := googleuuid.UUID(params.ListenerID)
	page, err := ParsePage(t, listenerID, params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""))
	if err != nil {
		return api.Fail[gen.ListListenerScriptRevisionsRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.Revisions(ctx, t, listenerID, page)
	if err != nil {
		return api.Fail[gen.ListListenerScriptRevisionsRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, func(row db.ListenerScript) []string {
		return []string{strconv.FormatInt(int64(row.Revision), 10)}
	})
	if err != nil {
		return api.Fail[gen.ListListenerScriptRevisionsRes](ctx, h.errs, err), nil
	}
	out := make([]gen.ScriptRevisionSummary, len(rows))
	for i, row := range rows {
		out[i] = summaryToAPI(row)
	}
	res := &gen.ListListenerScriptRevisionsOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
	if tokens.Next != "" {
		res.XNextPageToken = gen.NewOptString(tokens.Next)
	}
	return res, nil
}

// CreateListenerScriptRevision saves, compiles, and validates a new draft.
func (h *Handler) CreateListenerScriptRevision(ctx context.Context, req *gen.CreateScriptRevisionRequest, params gen.CreateListenerScriptRevisionParams) (gen.CreateListenerScriptRevisionRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.CreateListenerScriptRevisionRes](ctx, h.errs, err), nil
	}
	actor, ok := identity.FromContext(ctx)
	if !ok {
		return api.Fail[gen.CreateListenerScriptRevisionRes](ctx, h.errs, errNoPrincipal), nil
	}
	listenerID := googleuuid.UUID(params.ListenerID)
	created, err := h.svc.Create(ctx, t, actor, listenerID, req.Source)
	if err != nil {
		return api.Fail[gen.CreateListenerScriptRevisionRes](ctx, h.errs, err), nil
	}
	response, err := revisionToAPI(created)
	if err != nil {
		return api.Fail[gen.CreateListenerScriptRevisionRes](ctx, h.errs, err), nil
	}
	location := "/v1/tenants/" + string(params.Slug) + "/listeners/" + listenerID.String() +
		"/script/revisions/" + strconv.FormatInt(int64(created.Revision), 10)
	return &gen.ScriptRevisionHeaders{Location: gen.NewOptString(location), XTraceID: api.TraceID(ctx), Response: response}, nil
}

// GetListenerScriptRevision returns one revision with its source.
func (h *Handler) GetListenerScriptRevision(ctx context.Context, params gen.GetListenerScriptRevisionParams) (gen.GetListenerScriptRevisionRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetListenerScriptRevisionRes](ctx, h.errs, err), nil
	}
	row, err := h.svc.Revision(ctx, t, googleuuid.UUID(params.ListenerID), params.Revision)
	if err != nil {
		return api.Fail[gen.GetListenerScriptRevisionRes](ctx, h.errs, err), nil
	}
	response, err := revisionToAPI(row)
	if err != nil {
		return api.Fail[gen.GetListenerScriptRevisionRes](ctx, h.errs, err), nil
	}
	return &gen.GetListenerScriptRevisionOKHeaders{XTraceID: api.TraceID(ctx), Response: response}, nil
}

// SimulateListenerScriptRevision runs a revision against a synthesized fixture.
func (h *Handler) SimulateListenerScriptRevision(ctx context.Context, req *gen.SimulateScriptRevisionRequest, params gen.SimulateListenerScriptRevisionParams) (gen.SimulateListenerScriptRevisionRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.SimulateListenerScriptRevisionRes](ctx, h.errs, err), nil
	}
	outcome, err := h.svc.Simulate(ctx, t, googleuuid.UUID(params.ListenerID), params.Revision, simulationInput(req))
	if err != nil {
		return api.Fail[gen.SimulateListenerScriptRevisionRes](ctx, h.errs, err), nil
	}
	return &gen.ScriptSimulationResultHeaders{XTraceID: api.TraceID(ctx), Response: simulationResultToAPI(outcome)}, nil
}

// PublishListenerScriptRevision makes a publishable revision live.
func (h *Handler) PublishListenerScriptRevision(ctx context.Context, params gen.PublishListenerScriptRevisionParams) (gen.PublishListenerScriptRevisionRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.PublishListenerScriptRevisionRes](ctx, h.errs, err), nil
	}
	actor, ok := identity.FromContext(ctx)
	if !ok {
		return api.Fail[gen.PublishListenerScriptRevisionRes](ctx, h.errs, errNoPrincipal), nil
	}
	script, err := h.svc.Publish(ctx, t, actor, googleuuid.UUID(params.ListenerID), params.Revision)
	if err != nil {
		return api.Fail[gen.PublishListenerScriptRevisionRes](ctx, h.errs, err), nil
	}
	response, err := scriptToAPI(script)
	if err != nil {
		return api.Fail[gen.PublishListenerScriptRevisionRes](ctx, h.errs, err), nil
	}
	return &gen.ListenerScriptHeaders{XTraceID: api.TraceID(ctx), Response: response}, nil
}

// RollbackListenerScript points the listener at a previously published revision.
func (h *Handler) RollbackListenerScript(ctx context.Context, req *gen.RollbackListenerScriptRequest, params gen.RollbackListenerScriptParams) (gen.RollbackListenerScriptRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.RollbackListenerScriptRes](ctx, h.errs, err), nil
	}
	actor, ok := identity.FromContext(ctx)
	if !ok {
		return api.Fail[gen.RollbackListenerScriptRes](ctx, h.errs, errNoPrincipal), nil
	}
	script, err := h.svc.Rollback(ctx, t, actor, googleuuid.UUID(params.ListenerID), req.Revision)
	if err != nil {
		return api.Fail[gen.RollbackListenerScriptRes](ctx, h.errs, err), nil
	}
	response, err := scriptToAPI(script)
	if err != nil {
		return api.Fail[gen.RollbackListenerScriptRes](ctx, h.errs, err), nil
	}
	return &gen.ListenerScriptHeaders{XTraceID: api.TraceID(ctx), Response: response}, nil
}

// ExportListenerScript renders the published revision's source and manifest.
func (h *Handler) ExportListenerScript(ctx context.Context, params gen.ExportListenerScriptParams) (gen.ExportListenerScriptRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ExportListenerScriptRes](ctx, h.errs, err), nil
	}
	export, err := h.svc.Export(ctx, t, googleuuid.UUID(params.ListenerID))
	if err != nil {
		return api.Fail[gen.ExportListenerScriptRes](ctx, h.errs, err), nil
	}
	response := gen.ExportedListenerScript{
		ListenerID: uuid.UUID(export.ListenerID), Revision: export.Revision,
		Source: export.Source, Dependencies: dependenciesToAPI(export.Dependencies),
	}
	return &gen.ExportedListenerScriptHeaders{XTraceID: api.TraceID(ctx), Response: response}, nil
}

// UpdateListenerScriptBodyAccess opts an MTA listener in or out of body access.
func (h *Handler) UpdateListenerScriptBodyAccess(ctx context.Context, req *gen.UpdateListenerScriptBodyAccessRequest, params gen.UpdateListenerScriptBodyAccessParams) (gen.UpdateListenerScriptBodyAccessRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.UpdateListenerScriptBodyAccessRes](ctx, h.errs, err), nil
	}
	script, err := h.svc.SetBodyAccess(ctx, t, googleuuid.UUID(params.ListenerID), req.Enabled)
	if err != nil {
		return api.Fail[gen.UpdateListenerScriptBodyAccessRes](ctx, h.errs, err), nil
	}
	response, err := scriptToAPI(script)
	if err != nil {
		return api.Fail[gen.UpdateListenerScriptBodyAccessRes](ctx, h.errs, err), nil
	}
	return &gen.ListenerScriptHeaders{XTraceID: api.TraceID(ctx), Response: response}, nil
}

// simulationInput converts a request into the service's simulation input.
func simulationInput(req *gen.SimulateScriptRevisionRequest) SimulationInput {
	fixture, _ := req.Fixture.Get()
	in := SimulationInput{
		Fixture:       simulationFixture(fixture),
		HTTPStubs:     make([]HTTPStub, 0, len(req.HTTPStubs)),
		RecipientSets: req.RecipientSets.Or(nil),
	}
	for _, stub := range req.HTTPStubs {
		in.HTTPStubs = append(in.HTTPStubs, HTTPStub{
			Endpoint: stub.Endpoint, Status: int(stub.Status.Or(0)), Body: stub.Body.Or(""),
			Headers: stub.Headers.Or(nil), Error: stub.Error.Or(""),
		})
	}
	return in
}

// simulationFixture converts the contract's fixture into the simulator's message model.
func simulationFixture(fixture gen.SimulationFixture) SimulationFixture {
	out := SimulationFixture{
		MailFrom: fixture.MailFrom.Or(""), RcptTo: fixture.RcptTo, RemoteAddr: fixture.RemoteAddr.Or(""),
		EhloName: fixture.EhloName.Or(""), BodyText: fixture.BodyText.Or(""), BodyHTML: fixture.BodyHTML.Or(""),
	}
	if value, ok := fixture.TLSActive.Get(); ok {
		out.TLSActive = &value
	}
	if value, ok := fixture.SizeBytes.Get(); ok {
		out.SizeBytes = &value
	}
	if value, ok := fixture.ReceivedAt.Get(); ok {
		out.ReceivedAt = &value
	}
	for _, header := range fixture.Headers {
		out.Headers = append(out.Headers, SimulationHeader{Name: header.Name, Value: header.Value})
	}
	for _, attachment := range fixture.Attachments {
		out.Attachments = append(out.Attachments, SimulationAttachment{
			Filename: attachment.Filename.Or(""), ContentType: attachment.ContentType.Or(""),
			SizeBytes: attachment.SizeBytes.Or(0), Inline: attachment.Inline.Or(false),
		})
	}
	if value, ok := fixture.Auth.Get(); ok {
		out.Auth = rawOverrides(value)
	}
	if value, ok := fixture.Verdicts.Get(); ok {
		out.Verdicts = rawOverrides(value)
	}
	return out
}

// rawOverrides converts the contract's free-form override values to raw JSON, whatever byte-slice
// type the generated model uses.
func rawOverrides[R ~[]byte](value map[string]R) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(value))
	for key, raw := range value {
		out[key] = json.RawMessage(raw)
	}
	return out
}
