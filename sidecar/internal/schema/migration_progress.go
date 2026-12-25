package schema

import "context"

type progressKey struct{}

// WithProgress reports completed migration steps to this database's owner.
// The callback runs inline and must not query the database being prepared.
func WithProgress(ctx context.Context, fn func(done, total int)) context.Context {
	return context.WithValue(ctx, progressKey{}, fn)
}

func reportProgress(ctx context.Context, done, total int) {
	if fn, _ := ctx.Value(progressKey{}).(func(int, int)); fn != nil {
		fn(done, total)
	}
}
