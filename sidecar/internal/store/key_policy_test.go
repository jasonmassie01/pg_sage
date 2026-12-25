package store

import (
	"errors"
	"github.com/jackc/pgx/v5/pgxpool"
	"sync"
	"testing"
)

func TestMissingKeyBlocksOnlyAffectedSecretWrites(t *testing.T) {
	pool := new(pgxpool.Pool)
	SetKeyFailure(pool, ErrKeyMissing)
	defer SetKeyFailure(nil, nil)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cs := NewConfigStore(pool).WithKeyring(nil)
			if v, err := cs.sealForStorage("llm.api_key", "should-not-store", 0); !errors.Is(err, ErrKeyMissing) || v != "" {
				t.Error("plaintext write accepted")
			}
			if v, err := cs.sealForStorage("log.level", "debug", 0); err != nil || v != "debug" {
				t.Error("ordinary settings blocked")
			}
			n := NewNotificationStore(pool, nil)
			if b, err := n.encodeConfig(map[string]string{"webhook_url": "secret"}, 1); !errors.Is(err, ErrKeyMissing) || len(b) > 0 {
				t.Error("channel persisted")
			}
		}()
	}
	wg.Wait()
	if keyFailure(new(pgxpool.Pool)) != nil {
		t.Fatal("guard escaped the owning control database")
	}
}
