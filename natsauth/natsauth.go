// Package natsauth renders the NATS authorization configuration and the
// per-service credentials the deployment consumes. It is the Go replacement for
// mxRaven's create-nats-secrets.sh: the permission table lives here, next to the
// bus subjects, and is reviewed as code.
package natsauth

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"sort"
	"strings"

	"corbie.sh/bus"
	"corbie.sh/store/spool"
)

// InboxPrefix is the shared inbox space; every service gets its own suffix so
// one service cannot read another's replies.
const InboxPrefix = "_INBOX.corbie."

// Consumer names are part of the deployed contract; they match the service
// defaults in config and are repeated here so this package stays a pure
// subject-table library.
const (
	feedbackConsumerName     = "smtp-feedback"
	feedbackRawConsumerName  = "smtp-feedback-raw"
	ledgerWriterConsumerName = "ledger-writer"
)

// ServiceNames are the in-cluster users of the hub account. Edge agents are
// minted by the auth callout and never appear here.
func ServiceNames() []string {
	return []string{
		"nats",
		"controlplane",
		"scheduler",
		"submission",
		"mta",
		"archive",
		"outcomes",
		"feedback",
		"ledgerwriter",
		"rawmessage",
	}
}

// Credentials is the material one render needs. Passwords are generated once per
// bootstrap and preserved on reconciliation.
type Credentials struct {
	Services map[string]string
	// ClientTier is the leafnode user the tier dials the hub with.
	ClientTier string
	// BootstrapTier owns the tier's CLIENT_NOTIFY mirror.
	BootstrapTier string
	// ControlPlaneTier manages the per-listener durables on the tier.
	ControlPlaneTier string
	// AuthCallout is the tier's callout identity.
	AuthCallout string
	// IssuerSeed and XKeySeed are the tier callout's signing and sealing seeds.
	IssuerSeed string
	XKeySeed   string
	// IssuerPublic and XKeyPublic are derived from the tier callout seeds.
	IssuerPublic string
	XKeyPublic   string
	// HubCallout is the hub callout's static user password.
	HubCallout string
	// HubIssuerSeed/HubXKeySeed are the hub callout's signing and sealing seeds.
	HubIssuerSeed string
	HubXKeySeed   string
	// HubIssuerPublic/HubXKeyPublic are derived from the hub callout seeds.
	HubIssuerPublic string
	HubXKeyPublic   string
	// HubPlaceholderPublic is the nkey user in the SYS account whose seed is
	// discarded. The server needs an nkey user so it sends a nonce to agents.
	HubPlaceholderPublic string
}

// NewCredentials generates every password. It does not generate the callout
// seeds; the caller derives those with natskeys so the private half is printed
// only when it is first created.
func NewCredentials() (Credentials, error) {
	names := ServiceNames()
	c := Credentials{Services: make(map[string]string, len(names))}
	for _, name := range names {
		password, err := randomPassword()
		if err != nil {
			return Credentials{}, err
		}
		c.Services[name] = password
	}
	for _, target := range []*string{&c.ClientTier, &c.BootstrapTier, &c.ControlPlaneTier, &c.AuthCallout, &c.HubCallout} {
		password, err := randomPassword()
		if err != nil {
			return Credentials{}, err
		}
		*target = password
	}
	return c, nil
}

func randomPassword() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("natsauth: generate password: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

// ServicePermissions returns one hub service's publish and subscribe grants.
// It exists for diagnostics and the permission test, never for rendering.
func ServicePermissions(name string, profile bus.StreamProfile) (publish, subscribe []string, ok bool) {
	for _, u := range hubUsers(profile, Credentials{}) {
		if u.name == name {
			return append([]string(nil), u.publish...), append([]string(nil), u.subscribe...), true
		}
	}
	return nil, nil, false
}

// RenderHub writes the hub's authorization block. It must be valid for the
// nats-server version the chart runs.
func RenderHub(w io.Writer, profile bus.StreamProfile, c Credentials) error {
	if err := validateHub(c); err != nil {
		return err
	}
	users := hubUsers(profile, c)
	users = append(users, hubCalloutUser(c), tierLeafnodeUser(c))
	if _, err := io.WriteString(w, "accounts {\n  BUS {\n    jetstream: enabled\n    users = [\n"); err != nil {
		return err
	}
	for i, u := range users {
		if err := writeUser(w, u, i == len(users)-1); err != nil {
			return err
		}
	}
	if _, err := io.WriteString(w, "    ]\n  }\n"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "  SYS {\n    users = [ { nkey: %q, permissions: { publish: { deny: %q }, subscribe: { deny: %q } } } ]\n  }\n}\n",
		c.HubPlaceholderPublic, ">", ">"); err != nil {
		return err
	}
	if _, err := io.WriteString(w, "system_account: SYS\nauthorization {\n  auth_callout {\n"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "    issuer: %q\n    xkey: %q\n    account: BUS\n    auth_users: [%s]\n",
		c.HubIssuerPublic, c.HubXKeyPublic, quotedList(staticUserNames())); err != nil {
		return err
	}
	_, err := io.WriteString(w, "  }\n}\n")
	return err
}

// RenderClient writes the client tier's accounts and its leafnode remote.
func RenderClient(w io.Writer, c Credentials, hubHost, caFile string) error {
	if err := validateServices(c); err != nil {
		return err
	}
	if err := validateCallout(c); err != nil {
		return err
	}
	if strings.TrimSpace(hubHost) == "" || strings.TrimSpace(caFile) == "" {
		return fmt.Errorf("natsauth: hub host and CA file are required")
	}
	var b strings.Builder
	b.WriteString("accounts {\n")
	b.WriteString("  AUTH: {\n")
	fmt.Fprintf(&b, "    users: [ { user: %q, password: %q } ]\n", "nats-auth-callout", c.AuthCallout)
	b.WriteString("  }\n")
	b.WriteString("  CLIENT: {\n    jetstream: enabled\n    users: [\n")
	users := []user{
		tierUser("nats-bootstrap-tier", c.BootstrapTier, tierBootstrapPublish(), "_INBOX.>"),
		tierUser("nats-control-plane-tier", c.ControlPlaneTier, tierControlPlanePublish(), "_INBOX.>"),
	}
	for i, u := range users {
		if err := writeUser(&b, u, i == len(users)-1); err != nil {
			return err
		}
	}
	b.WriteString("    ]\n  }\n}\n")
	b.WriteString("authorization {\n  auth_callout {\n")
	fmt.Fprintf(&b, "    issuer: %q\n", c.IssuerPublic)
	fmt.Fprintf(&b, "    xkey: %q\n", c.XKeyPublic)
	b.WriteString("    auth_users: [ \"nats-auth-callout\", \"nats-bootstrap-tier\", \"nats-control-plane-tier\" ]\n")
	b.WriteString("    account: AUTH\n  }\n}\n")
	b.WriteString("leafnodes {\n  remotes: [\n    {\n")
	fmt.Fprintf(&b, "      urls: [ %q ]\n", "nats://nats-client-tier:"+c.ClientTier+"@"+strings.TrimSpace(hubHost)+":7422")
	fmt.Fprintf(&b, "      tls: { ca_file: %q }\n", caFile)
	b.WriteString("      account: CLIENT\n    }\n  ]\n}\n")
	_, err := io.WriteString(w, b.String())
	return err
}

type user struct {
	name       string
	password   string
	publish    []string
	subscribe  []string
	connection []string
}

func writeUser(w io.Writer, u user, last bool) error {
	if _, err := fmt.Fprintf(w, "    { user: %q, password: %q", u.name, u.password); err != nil {
		return err
	}
	if len(u.connection) > 0 {
		if _, err := fmt.Fprintf(w, ", allowed_connection_types: [%s]", quotedList(u.connection)); err != nil {
			return err
		}
	}
	if _, err := io.WriteString(w, ",\n      permissions: {"); err != nil {
		return err
	}
	wrote := false
	if len(u.publish) > 0 {
		if _, err := fmt.Fprintf(w, " publish: { allow: [%s] }", quotedList(u.publish)); err != nil {
			return err
		}
		wrote = true
	}
	if len(u.subscribe) > 0 {
		if wrote {
			if _, err := io.WriteString(w, ","); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintf(w, " subscribe: { allow: [%s] }", quotedList(u.subscribe)); err != nil {
			return err
		}
	}
	if _, err := io.WriteString(w, " } }"); err != nil {
		return err
	}
	if !last {
		_, err := io.WriteString(w, ",\n")
		return err
	}
	_, err := io.WriteString(w, "\n")
	return err
}

func quotedList(values []string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = fmt.Sprintf("%q", value)
	}
	return strings.Join(quoted, ", ")
}

func validateServices(c Credentials) error {
	for _, name := range ServiceNames() {
		if strings.TrimSpace(c.Services[name]) == "" {
			return fmt.Errorf("natsauth: no password for service %q", name)
		}
	}
	for name, value := range map[string]string{
		"client tier": c.ClientTier, "bootstrap tier": c.BootstrapTier,
		"control-plane tier": c.ControlPlaneTier, "auth callout": c.AuthCallout,
	} {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("natsauth: %s material is empty", name)
		}
	}
	return nil
}

func validateHub(c Credentials) error {
	if err := validateServices(c); err != nil {
		return err
	}
	if strings.TrimSpace(c.HubCallout) == "" || strings.TrimSpace(c.HubPlaceholderPublic) == "" ||
		strings.TrimSpace(c.HubIssuerPublic) == "" || strings.TrimSpace(c.HubXKeyPublic) == "" {
		return fmt.Errorf("natsauth: hub callout material is required")
	}
	return nil
}

func validateCallout(c Credentials) error {
	if strings.TrimSpace(c.IssuerPublic) == "" || strings.TrimSpace(c.XKeyPublic) == "" {
		return fmt.Errorf("natsauth: callout public keys are required")
	}
	return nil
}

func hubUsers(profile bus.StreamProfile, c Credentials) []user {
	return []user{
		serviceUser("nats", c.Services["nats"], bootstrapPublish(profile), nil),
		serviceUser("controlplane", c.Services["controlplane"], controlPlanePublish(), []string{"relay.credentials.*", InboxPrefix + "controlplane.>"}),
		serviceUser("scheduler", c.Services["scheduler"], schedulerPublish(), nil),
		serviceUser("submission", c.Services["submission"], acceptPublish(false), nil),
		serviceUser("mta", c.Services["mta"], acceptPublish(true), nil),
		serviceUser("archive", c.Services["archive"], archivePublish(), nil),
		serviceUser("outcomes", c.Services["outcomes"], outcomePublish(), nil),
		serviceUser("feedback", c.Services["feedback"], feedbackPublish(), nil),
		serviceUser("ledgerwriter", c.Services["ledgerwriter"], ledgerWriterPublish(), nil),
		serviceUser("rawmessage", c.Services["rawmessage"], objectReadGrant(spool.Bucket), nil),
	}
}

func serviceUser(name, password string, publish, subscribe []string) user {
	if subscribe == nil {
		subscribe = []string{InboxPrefix + name + ".>"}
	}
	return user{name: name, password: password, publish: publish, subscribe: subscribe}
}

func hubCalloutUser(c Credentials) user {
	return user{
		name: "nats-auth-callout", password: c.HubCallout,
		publish:   []string{"_INBOX.>", "$SYS._INBOX.>"},
		subscribe: []string{"$SYS.REQ.USER.AUTH", InboxPrefix + "nats-auth-callout.>"},
	}
}

// staticUserNames are the users exempt from the hub callout. Every static user
// must appear here, or the server sends it to the callout and it is refused as
// an unknown API key.
func staticUserNames() []string {
	names := append([]string{}, ServiceNames()...)
	return append(names, "nats-auth-callout", "nats-client-tier")
}

func tierLeafnodeUser(c Credentials) user {
	return user{
		name: "nats-client-tier", password: c.ClientTier,
		connection: []string{"LEAFNODE"},
		publish: []string{
			"$JS.corbie.API.INFO",
			"$JS.corbie.API.STREAM.INFO.CLIENT_NOTIFY",
			"$JS.corbie.API.CONSUMER.INFO.CLIENT_NOTIFY.>",
			"$JS.corbie.API.CONSUMER.CREATE.CLIENT_NOTIFY.>",
			"$JS.corbie.API.CONSUMER.DELETE.CLIENT_NOTIFY.*",
			"$JS.FC.CLIENT_NOTIFY.>",
			"$JS.FC.*.*.CLIENT_NOTIFY.>",
		},
		subscribe: []string{"DELIVER.CLIENT_TIER.>", "$JS.corbie.API.>", "$JSC.R.>"},
	}
}

func tierUser(name, password string, publish []string, subscribe string) user {
	return user{name: name, password: password, publish: publish, subscribe: []string{subscribe}}
}

func tierBootstrapPublish() []string {
	return []string{
		"$JS.API.INFO",
		"$JS.API.STREAM.CREATE.CLIENT_NOTIFY", "$JS.API.STREAM.UPDATE.CLIENT_NOTIFY",
		"$JS.API.STREAM.INFO.CLIENT_NOTIFY", "$JS.API.STREAM.DELETE.CLIENT_NOTIFY",
	}
}

func tierControlPlanePublish() []string {
	return []string{
		"$JS.API.INFO", "$JS.API.STREAM.INFO.CLIENT_NOTIFY",
		"$JS.API.CONSUMER.INFO.CLIENT_NOTIFY.>",
		"$JS.API.CONSUMER.DELETE.CLIENT_NOTIFY.*",
		"$JS.API.CONSUMER.CREATE.CLIENT_NOTIFY.*." + bus.ClientNotifySubjectWildcard,
		"$JS.API.CONSUMER.MSG.NEXT.CLIENT_NOTIFY.>",
		"$JS.ACK.CLIENT_NOTIFY.>",
	}
}

func bootstrapPublish(profile bus.StreamProfile) []string {
	publish := []string{"$JS.API.INFO"}
	for _, spec := range bus.StreamSpecifications(profile) {
		publish = append(publish,
			"$JS.API.STREAM.CREATE."+spec.Name, "$JS.API.STREAM.UPDATE."+spec.Name,
			"$JS.API.STREAM.INFO."+spec.Name, "$JS.API.STREAM.DELETE."+spec.Name)
	}
	for _, spec := range bus.BucketSpecifications(profile) {
		stream := "KV_" + spec.Bucket
		publish = append(publish,
			"$JS.API.STREAM.CREATE."+stream, "$JS.API.STREAM.UPDATE."+stream,
			"$JS.API.STREAM.INFO."+stream)
	}
	stream := "OBJ_" + spool.Bucket
	publish = append(publish,
		"$JS.API.STREAM.CREATE."+stream, "$JS.API.STREAM.UPDATE."+stream,
		"$JS.API.STREAM.INFO."+stream)
	// Pool streams are created after the static bootstrap when a pool is added. NATS
	// permissions cannot match a prefix inside a token, and a pool stream's name is
	// EGRESS_<uuid>, so this setup identity gets the stream API rather than the exact
	// pool names. It exists only for the bootstrap job.
	publish = append(publish,
		"$JS.API.STREAM.NAMES",
		"$JS.API.STREAM.CREATE.>", "$JS.API.STREAM.UPDATE.>",
		"$JS.API.STREAM.INFO.>", "$JS.API.STREAM.DELETE.>",
		"$JS.API.CONSUMER.CREATE.>", "$JS.API.CONSUMER.INFO.>",
		"$JS.API.CONSUMER.DELETE.>", "$JS.API.CONSUMER.MSG.NEXT.>")
	// The bootstrap identity seeds the local edge agent's configuration. It already owns the
	// streams; this adds only the key-value write the seed needs.
	publish = append(publish, "$KV."+bus.EdgeAgentsBucket+".>")
	return publish
}

func controlPlanePublish() []string {
	publish := []string{
		bus.DNSVerificationSubject, bus.TenantReconciliationSubject,
		"$JS.API.STREAM.INFO." + bus.ReconciliationStreamName,
		"$JS.API.STREAM.INFO." + bus.ClientNotifyStreamName,
		"$JS.API.CONSUMER.CREATE." + bus.ClientNotifyStreamName + ".*." + bus.ClientNotifySubjectWildcard,
		"$JS.API.CONSUMER.INFO." + bus.ClientNotifyStreamName + ".*",
		"$JS.API.CONSUMER.DELETE." + bus.ClientNotifyStreamName + ".*",
		"$JS.API.STREAM.NAMES",
		"$JS.API.CONSUMER.NAMES." + bus.ClientNotifyStreamName,
		"$JS.API.CONSUMER.MSG.NEXT." + bus.ClientNotifyStreamName + ".>",
		"$JS.ACK." + bus.ClientNotifyStreamName + ".>",
	}
	publish = append(publish, kvWriteGrant(bus.EdgeHoldsBucket)...)
	// The pool journal projects agent configuration and suppression lists into their buckets, and
	// reconciles drift by listing the buckets' keys.
	publish = append(publish, kvWriteGrant(bus.EdgeAgentsBucket)...)
	publish = append(publish, kvWriteGrant(bus.SuppressionBucket)...)
	// The journal converges one dynamic EGRESS_<pool> stream per pool. NATS cannot express a
	// prefix inside a token, so the control plane needs the stream API rather than exact names.
	publish = append(publish,
		"$JS.API.STREAM.NAMES",
		"$JS.API.STREAM.CREATE.>", "$JS.API.STREAM.UPDATE.>",
		"$JS.API.STREAM.INFO.>", "$JS.API.STREAM.DELETE.>",
		"$JS.API.CONSUMER.CREATE.>", "$JS.API.CONSUMER.INFO.>",
		"$JS.API.CONSUMER.DELETE.>",
	)
	// The agent report consumer reads the fleet's reports.
	publish = append(publish, consumerGrant(bus.EdgeReportsStreamName, "controlplane-reports", bus.EdgeReportsSubjectPrefix+">")...)
	return publish
}

func schedulerPublish() []string {
	publish := consumerGrant(bus.ReconciliationStreamName, "reconcile-dns-verification", bus.DNSVerificationSubject)
	publish = append(publish, kvWriteGrant(bus.EdgeHoldsBucket)...)
	return publish
}

func acceptPublish(withFeedback bool) []string {
	publish := []string{
		bus.SMTPEgressSubjectPrefix + ">",
		bus.S3EgressSubject,
		bus.MailLedgerSubject, bus.MailLedgerBatchSubject,
		"tenant.*.listener.*.events.accepted", "tenant.*.listener.*.events.fault",
		"$JS.API.STREAM.INFO." + bus.S3EgressStreamName,
		"$JS.API.STREAM.INFO." + bus.MailLedgerStreamName,
		"$JS.API.STREAM.INFO." + bus.ClientNotifyStreamName,
		"$JS.API.STREAM.INFO.>",
	}
	if withFeedback {
		publish = append(publish, bus.SMTPFeedbackRawSubject,
			"$JS.API.STREAM.INFO."+bus.SMTPFeedbackStreamName)
	}
	publish = append(publish, objectWriteGrant(spool.Bucket)...)
	return publish
}

func archivePublish() []string {
	publish := []string{
		bus.MailLedgerSubject, bus.MailLedgerBatchSubject,
		"tenant.*.listener.*.events.attempt",
		"$JS.API.STREAM.INFO." + bus.MailLedgerStreamName,
		"$JS.API.STREAM.INFO." + bus.ClientNotifyStreamName,
	}
	publish = append(publish, objectReadGrant(spool.Bucket)...)
	return append(publish, consumerWildcardGrant(bus.S3EgressStreamName)...)
}

func ledgerWriterPublish() []string {
	publish := consumerGrant(bus.MailLedgerStreamName, ledgerWriterConsumerName, bus.MailLedgerSubject)
	return append(publish, consumerGrant(bus.MailLedgerStreamName, ledgerWriterConsumerName+"-batch", bus.MailLedgerBatchSubject)...)
}

func outcomePublish() []string {
	publish := []string{
		bus.SMTPEgressSubjectPrefix + ">", bus.MailLedgerSubject, bus.MailLedgerBatchSubject,
		"tenant.*.listener.*.events.attempt",
		"$JS.API.STREAM.INFO." + bus.MailLedgerStreamName,
		"$JS.API.STREAM.INFO." + bus.ClientNotifyStreamName,
		"$JS.API.STREAM.INFO.>",
	}
	publish = append(publish, objectReadGrant(spool.Bucket)...)
	return append(publish, consumerGrant(bus.OutcomesStreamName, "outcomes", bus.OutcomesSubjectWildcard)...)
}

func feedbackPublish() []string {
	publish := []string{bus.MailLedgerSubject}
	publish = append(publish, consumerGrant(bus.SMTPFeedbackStreamName, feedbackConsumerName, bus.SMTPFeedbackSubject)...)
	publish = append(publish, consumerGrant(bus.SMTPFeedbackStreamName, feedbackRawConsumerName, bus.SMTPFeedbackRawSubject)...)
	publish = append(publish, consumerGrant(bus.MailLedgerStreamName, feedbackConsumerName+"-reputation", bus.MailLedgerSubject)...)
	return publish
}

func consumerWildcardGrant(stream string) []string {
	return []string{
		"$JS.API.STREAM.INFO." + stream,
		"$JS.API.CONSUMER.CREATE." + stream + ".>",
		"$JS.API.CONSUMER.INFO." + stream + ".>",
		"$JS.API.CONSUMER.DELETE." + stream + ".>",
		"$JS.API.CONSUMER.MSG.NEXT." + stream + ".>",
		"$JS.ACK." + stream + ".>",
	}
}

func consumerGrant(stream, consumer, filter string) []string {
	return []string{
		"$JS.API.STREAM.INFO." + stream,
		"$JS.API.CONSUMER.CREATE." + stream + "." + consumer + "." + filter,
		"$JS.API.CONSUMER.INFO." + stream + "." + consumer,
		"$JS.API.CONSUMER.DELETE." + stream + "." + consumer,
		"$JS.API.CONSUMER.MSG.NEXT." + stream + "." + consumer,
		"$JS.ACK." + stream + "." + consumer + ".>",
	}
}

func objectWriteGrant(bucket string) []string {
	return []string{
		"$JS.API.STREAM.INFO.OBJ_" + bucket,
		"$JS.API.DIRECT.GET.OBJ_" + bucket + ".>",
		"$O." + bucket + ".C.>", "$O." + bucket + ".M.>",
	}
}

func objectReadGrant(bucket string) []string {
	return append(orderedReadGrant("OBJ_"+bucket, "$O."+bucket+".C.>"),
		"$JS.API.DIRECT.GET.OBJ_"+bucket+".$O."+bucket+".M.*")
}

func orderedReadGrant(stream, filter string) []string {
	return []string{
		"$JS.API.STREAM.INFO." + stream,
		"$JS.API.CONSUMER.CREATE." + stream + ".*." + filter,
		"$JS.API.CONSUMER.INFO." + stream + ".*",
		"$JS.API.CONSUMER.MSG.NEXT." + stream + ".*",
		"$JS.API.CONSUMER.DELETE." + stream + ".*",
	}
}

func kvWriteGrant(bucket string) []string {
	return append(consumerWildcardGrant("KV_"+bucket), "$KV."+bucket+".>")
}

// SortedSubjects is a stable deduplicated copy for tests and diagnostics.
func SortedSubjects(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

// EventSubjects documents the notification kinds the permission table covers.
func EventSubjects() []string {
	return []string{
		"tenant.*.listener.*.events.accepted",
		"tenant.*.listener.*.events.fault",
		"tenant.*.listener.*.events.attempt",
	}
}
