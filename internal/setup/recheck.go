package setup

import "context"

type recheckKey struct{}

// Recheck marks an explicit diagnostic check, bypassing setup's slow cadence.
func Recheck(ctx context.Context) context.Context { return context.WithValue(ctx, recheckKey{}, true) }

// RecheckRequested is true only for an explicitly requested diagnostic check.
func RecheckRequested(ctx context.Context) bool { v, _ := ctx.Value(recheckKey{}).(bool); return v }
