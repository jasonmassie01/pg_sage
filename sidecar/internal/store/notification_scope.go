package store

import (
	"context"

	"github.com/pg-sage/sidecar/internal/notify"
)

// Preserve compatibility with existing callers that do not touch scope.
func (s *NotificationStore) CreateChannel(ctx context.Context, name, typ string,
	cfg map[string]string, userID int) (int, error) {
	return s.CreateChannelFor(ctx, name, typ, cfg, userID, nil)
}

func (s *NotificationStore) UpdateChannel(ctx context.Context, id int, name string,
	cfg map[string]string, enabled bool) error {
	return s.UpdateChannelFor(ctx, id, name, cfg, enabled, nil)
}

func (s *NotificationStore) TestDestination(ctx context.Context, typ string,
	cfg map[string]string) error {
	if err := validateChannelType(typ); err != nil {
		return err
	}
	if err := s.validateChannel(typ, cfg); err != nil {
		return err
	}
	candidate := notify.Channel{Type: typ, Config: cfg, Enabled: true}
	if s.dispatcher == nil || s.dispatcher.TestDestination(ctx, candidate) != nil {
		return ErrTestDeliveryFailed
	}
	return nil
}
