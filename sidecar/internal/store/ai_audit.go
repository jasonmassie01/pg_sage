package store

import (
	"context"
	"fmt"
)

func (s *ConfigStore) AuditAIHistory(ctx context.Context, actor int) error {
	if s == nil || s.pool == nil || actor <= 0 {
		return fmt.Errorf("AI audit store unavailable")
	}
	_, err := s.pool.Exec(ctx, `/* pg_sage */ INSERT INTO sage.config_audit
 (key,old_value,new_value,changed_by_actor)
 VALUES ('ai_history_viewed','','request counts only',$1)`, fmt.Sprintf("user:%d", actor))
	return err
}

// CanSaveAIKey requires encryption for credentials entered in Setup.
func (s *ConfigStore) CanSaveAIKey() bool { return s != nil && s.keyring != nil }
