// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package listener is the control plane's listener resource: the SMTP entry points a workspace
// owns, their Rspamd scanning switch, and their client notification setting
// (ARCHITECTURE.md, "Control plane").
package listener

import (
	"context"
	"errors"

	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"uuid"

	"corbie.sh/bus"
	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/mail/mailfacts"
	"corbie.sh/quota"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
)

const (
	streamTypeTransactional = "transactional"
	streamTypeMarketing     = "marketing"
)

// Store is what the listener operations read and write. *db.Queries implements it.
type Store interface {
	LockTenantForListenerCreate(ctx context.Context, id uuid.UUID) (uuid.UUID, error)
	CreateListener(ctx context.Context, arg db.CreateListenerParams) (db.Listener, error)
	GetListenerByTenant(ctx context.Context, arg db.GetListenerByTenantParams) (db.Listener, error)
	ListListenersByTenant(ctx context.Context, arg db.ListListenersByTenantParams) ([]db.Listener, error)
	ListFilteredListenersByTenant(ctx context.Context, arg db.ListFilteredListenersByTenantParams) ([]db.Listener, error)
	SetListenerDisplayNameByTenant(ctx context.Context, arg db.SetListenerDisplayNameByTenantParams) (db.Listener, error)
	SetListenerRspamdScanningByTenant(ctx context.Context, arg db.SetListenerRspamdScanningByTenantParams) (db.Listener, error)
	SetListenerNotificationsByTenant(ctx context.Context, arg db.SetListenerNotificationsByTenantParams) (db.Listener, error)
	DeleteListenerByTenant(ctx context.Context, arg db.DeleteListenerByTenantParams) (int64, error)
	ListNotificationListeners(ctx context.Context, arg db.ListNotificationListenersParams) ([]db.ListNotificationListenersRow, error)
	ListExistingListenerIDs(ctx context.Context, ids []uuid.UUID) ([]uuid.UUID, error)
}

// NotificationConsumers manages the per-listener durable consumers client notification reads are
// served from. *bus.NotificationConsumers implements it.
type NotificationConsumers interface {
	EnsureListenerConsumer(ctx context.Context, tenantID, listenerID uuid.UUID) error
	DeleteListenerConsumer(ctx context.Context, listenerID uuid.UUID) error
	// ListenerConsumers returns the consumers that exist, keyed by listener, each true when its
	// settings are current.
	ListenerConsumers(ctx context.Context) (map[uuid.UUID]bool, error)
}

// Options are what a Service is built from. Store and Logger are required; the rest are optional.
type Options struct {
	Store         Store
	Tx            api.TxRunner
	Notifications NotificationConsumers
	Logger        *slog.Logger
}

// Service holds the listener operations.
type Service struct {
	store         Store
	tx            api.TxRunner
	notifications NotificationConsumers
	logger        *slog.Logger
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.Store == nil || opts.Logger == nil {
		return nil, errors.New("listener: store and logger are required")
	}
	return &Service{store: opts.Store, tx: opts.Tx, notifications: opts.Notifications, logger: opts.Logger}, nil
}

// CreateInput is a listener to create.
type CreateInput struct {
	DisplayName  string
	ListenerType string
	StreamType   string
	// RspamdScanning is nil when the caller did not choose; MTA listeners then scan by default.
	RspamdScanning *bool
}

// Create adds a listener to the workspace, holding the workspace so two requests cannot both pass
// the same limit.
func (s *Service) Create(ctx context.Context, t tenant.Tenant, in CreateInput) (db.Listener, error) {
	displayName, err := api.DisplayName(in.DisplayName)
	if err != nil {
		return db.Listener{}, err
	}
	listenerType := in.ListenerType
	if listenerType != mailfacts.ListenerMTA && listenerType != mailfacts.ListenerSubmission {
		return db.Listener{}, api.Invalidf("listener_type must be 'submission' or 'mta'")
	}
	if in.StreamType != streamTypeTransactional && in.StreamType != streamTypeMarketing {
		return db.Listener{}, api.Invalidf("stream_type must be 'transactional' or 'marketing'")
	}
	if in.RspamdScanning != nil && *in.RspamdScanning && listenerType != mailfacts.ListenerMTA {
		return db.Listener{}, api.Invalidf("rspamd_scanning_enabled is only valid for mta listeners")
	}
	params := db.CreateListenerParams{
		TenantID:              t.ID,
		DisplayName:           displayName,
		ListenerType:          listenerType,
		StreamType:            in.StreamType,
		RspamdScanningEnabled: rspamdEnabled(listenerType, in.RspamdScanning),
	}
	if s.tx == nil {
		return s.store.CreateListener(ctx, params)
	}
	var created db.Listener
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		if _, err := q.LockTenantForListenerCreate(ctx, t.ID); err != nil {
			return fmt.Errorf("listener: lock workspace: %w", err)
		}
		if err := checkQuota(ctx, q, t.ID, listenerType); err != nil {
			return err
		}
		var err error
		created, err = q.CreateListener(ctx, params)
		if err != nil {
			return fmt.Errorf("listener: insert: %w", err)
		}
		return nil
	})
	if err != nil {
		return db.Listener{}, err
	}
	return created, nil
}

// checkQuota refuses one more listener when the workspace has reached its limit. It runs under the
// workspace lock, like the other resources' create paths.
func checkQuota(ctx context.Context, q db.Querier, tenantID uuid.UUID, listenerType string) error {
	enforcer, err := quota.New(q)
	if err != nil {
		return fmt.Errorf("listener: build quota enforcer: %w", err)
	}
	err = enforcer.CheckListenerCreate(ctx, tenantID, listenerType)
	var exceeded *quota.Error
	if errors.As(err, &exceeded) {
		return ErrQuotaExceeded
	}
	if err != nil {
		return fmt.Errorf("listener: check quota: %w", err)
	}
	return nil
}

// rspamdEnabled applies the contract's default: an MTA listener scans unless told otherwise, and a
// submission listener never scans.
func rspamdEnabled(listenerType string, configured *bool) bool {
	if listenerType != mailfacts.ListenerMTA {
		return false
	}
	if configured == nil {
		return true
	}
	return *configured
}

// Get returns the workspace's listener.
func (s *Service) Get(ctx context.Context, t tenant.Tenant, id uuid.UUID) (db.Listener, error) {
	return s.get(ctx, t, id)
}

func (s *Service) get(ctx context.Context, t tenant.Tenant, id uuid.UUID) (db.Listener, error) {
	row, err := s.store.GetListenerByTenant(ctx, db.GetListenerByTenantParams{ID: id, TenantID: t.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Listener{}, ErrNotFound
	}
	if err != nil {
		return db.Listener{}, fmt.Errorf("listener: read: %w", err)
	}
	return row, nil
}

// UpdateDisplayName replaces the listener's display name.
func (s *Service) UpdateDisplayName(ctx context.Context, t tenant.Tenant, id uuid.UUID, displayName string) (db.Listener, error) {
	displayName, err := api.DisplayName(displayName)
	if err != nil {
		return db.Listener{}, err
	}
	row, err := s.store.SetListenerDisplayNameByTenant(ctx, db.SetListenerDisplayNameByTenantParams{
		DisplayName: displayName, ID: id, TenantID: t.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Listener{}, ErrNotFound
	}
	if err != nil {
		return db.Listener{}, fmt.Errorf("listener: update display name: %w", err)
	}
	return row, nil
}

// UpdateRspamdScanning switches inbound Rspamd scanning on an MTA listener.
func (s *Service) UpdateRspamdScanning(ctx context.Context, t tenant.Tenant, id uuid.UUID, enabled bool) (db.Listener, error) {
	current, err := s.get(ctx, t, id)
	if err != nil {
		return db.Listener{}, err
	}
	if current.ListenerType != mailfacts.ListenerMTA {
		return db.Listener{}, ErrRspamdNotMTA
	}
	row, err := s.store.SetListenerRspamdScanningByTenant(ctx, db.SetListenerRspamdScanningByTenantParams{
		RspamdScanningEnabled: enabled, ID: id, TenantID: t.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Listener{}, ErrNotFound
	}
	if err != nil {
		return db.Listener{}, fmt.Errorf("listener: update rspamd scanning: %w", err)
	}
	return row, nil
}

// Delete removes the listener and then its notification consumer. Removing the consumer after the
// row means a failure leaves an inert consumer, never a live listener without the consumer its
// credentials were granted; the next convergence pass removes a consumer left this way.
func (s *Service) Delete(ctx context.Context, t tenant.Tenant, id uuid.UUID) error {
	if _, err := s.get(ctx, t, id); err != nil {
		return err
	}
	deleted, err := s.store.DeleteListenerByTenant(ctx, db.DeleteListenerByTenantParams{ID: id, TenantID: t.ID})
	if err != nil {
		return fmt.Errorf("listener: delete: %w", err)
	}
	if deleted == 0 {
		return ErrNotFound
	}
	s.removeConsumer(ctx, id)
	return nil
}

func (s *Service) removeConsumer(ctx context.Context, listenerID uuid.UUID) {
	if s.notifications == nil {
		return
	}
	if err := s.notifications.DeleteListenerConsumer(ctx, listenerID); err != nil {
		s.log(ctx).ErrorContext(ctx, "delete listener notification consumer failed", "listener_id", listenerID, "err", err)
	}
}

// Setting is a listener's client notification setting and the coordinates a client needs to read
// its events.
type Setting struct {
	Enabled  bool
	Subject  string
	Consumer string
}

// Notifications returns the listener's notification setting.
func (s *Service) Notifications(ctx context.Context, t tenant.Tenant, id uuid.UUID) (Setting, error) {
	row, err := s.get(ctx, t, id)
	if err != nil {
		return Setting{}, err
	}
	return toSetting(t.ID, row), nil
}

// SetNotifications enables or disables client notifications for a listener. The consumer is created
// before the setting flips, so a client that authenticates as it switches on finds the consumer it
// was just granted. The convergence pass recreates the consumer if it is later lost.
func (s *Service) SetNotifications(ctx context.Context, t tenant.Tenant, id uuid.UUID, enabled bool) (Setting, error) {
	current, err := s.get(ctx, t, id)
	if err != nil {
		return Setting{}, err
	}
	if enabled && !current.NotificationsEnabled {
		if s.notifications == nil {
			return Setting{}, ErrNotificationsUnavailable
		}
		if err := s.notifications.EnsureListenerConsumer(ctx, t.ID, current.ID); err != nil {
			return Setting{}, fmt.Errorf("listener: create notification consumer: %w", err)
		}
	}
	row, err := s.store.SetListenerNotificationsByTenant(ctx, db.SetListenerNotificationsByTenantParams{
		NotificationsEnabled: enabled, ID: id, TenantID: t.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Setting{}, ErrNotFound
	}
	if err != nil {
		return Setting{}, fmt.Errorf("listener: update notification setting: %w", err)
	}
	return toSetting(t.ID, row), nil
}

// toSetting renders the setting and the subject and consumer derived from the stream contract, so
// the API cannot disagree with the permissions the callout issues.
func toSetting(tenantID uuid.UUID, row db.Listener) Setting {
	return Setting{
		Enabled:  row.NotificationsEnabled,
		Subject:  bus.ClientNotifyListenerWildcard(tenantID.String(), row.ID.String()),
		Consumer: bus.ClientNotifyDurableName(row.ID.String()),
	}
}

func (s *Service) log(ctx context.Context) *slog.Logger {
	return telemetry.LoggerWithTrace(s.logger, ctx)
}
