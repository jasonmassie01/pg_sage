package main

import (
	"context"
	"time"

	"github.com/pg-sage/sidecar/internal/api"
	"github.com/pg-sage/sidecar/internal/fleet"

	"github.com/pg-sage/sidecar/internal/store"
)

// No schema work runs under the HTTP request or manager lock. Both supplied
// roles must connect before a new address replaces a working registration.
func previewMember(ctx context.Context, st *store.DatabaseStore, old store.DatabaseRecord, in store.DatabaseInput) error {
	ctx, cancel := context.WithTimeout(ctx, 9*time.Second)
	defer cancel()
	var observation, action string
	var err error
	id := old.ID
	if id == 0 {
		observation, action, err = st.PreviewCreate(in)
	} else {
		observation, err = st.GetUpdateConnectionString(ctx, id, in)
		if err == nil {
			action, err = st.GetUpdateActionConnectionString(ctx, id, in)
		}
	}
	if err != nil {
		return err
	}
	if id > 0 {
		current, err := st.Get(ctx, id)
		if err != nil {
			return err
		}
		if !current.UpdatedAt.Equal(old.UpdatedAt) {
			return store.ErrRemovalChanged
		}
	}
	return api.PreviewRegistration(ctx, observation, action)
}

func queueMetaCreate(ctx context.Context, mgr *fleet.DatabaseManager,
	state *metaDBState, in store.DatabaseInput, creator int) (*store.DatabaseRecord, error) {
	if err := previewMember(ctx, state.Store, store.DatabaseRecord{}, in); err != nil {
		return nil, err
	}
	var rec *store.DatabaseRecord
	err := mgr.WithLifecycle(ctx, func(op *fleet.LifecycleMutation) error {
		if err := op.ValidateRegistration(in.Name); err != nil {
			return err
		}
		id, err := state.Store.Create(ctx, in, creator)
		if err != nil {
			return err
		}
		rec, err = state.Store.Get(ctx, id)
		if err != nil {
			return err
		}
		return op.PublishRegistration(preparingInstance(*rec))
	})
	if err != nil {
		return nil, err
	}
	state.preparation.Submit(rec.ID)
	return rec, nil
}

func queueMetaUpdate(ctx context.Context, mgr *fleet.DatabaseManager,
	state *metaDBState, old store.DatabaseRecord, in store.DatabaseInput) (*store.DatabaseRecord, error) {
	if err := previewMember(ctx, state.Store, old, in); err != nil {
		return nil, err
	}
	var retired *fleet.DatabaseInstance
	var rec *store.DatabaseRecord
	err := mgr.WithLifecycle(ctx, func(op *fleet.LifecycleMutation) error {
		current, err := state.Store.Get(ctx, old.ID)
		if err != nil {
			return err
		}
		if !current.UpdatedAt.Equal(old.UpdatedAt) || current.Name != old.Name {
			return store.ErrRemovalChanged
		}
		retired = op.CurrentByDatabaseID(old.ID)
		if retired != nil {
			if _, err = op.ValidateReplacement(old.Name, in.Name, retired); err != nil {
				return err
			}
		} else if err = op.ValidateRegistration(in.Name); err != nil {
			return err
		}
		if err = state.Store.UpdateReviewed(ctx, old, in); err != nil {
			return err
		}
		// If the client disconnects after commit, unpublish the old target anyway.
		next := updatedDatabaseRecord(*current, in)
		rec = &next
		if retired == nil {
			return op.PublishRegistration(preparingInstance(next))
		}
		return op.PublishReplacement(old.Name, retired, preparingInstance(next))
	})
	if err != nil {
		return nil, err
	}
	state.preparation.Stop(old.ID)
	if retired != nil {
		if err := fleet.ShutdownInstance(ctx, retired); err != nil {
			logWarn("meta-db", "previous runtime of %q is draining", retired.Name)
		}
		if retired.Name != rec.Name && mgr.GetInstance(retired.Name) == nil {
			forgetRemovedDatabase(retired.Name)
		}
	}
	state.preparation.Submit(old.ID)
	return rec, nil
}

func preparingInstance(rec store.DatabaseRecord) *fleet.DatabaseInstance {
	inst := failedStoreInstance(rec, "Preparing this database.")
	inst.Status.Phase = "preparing"
	return inst
}
