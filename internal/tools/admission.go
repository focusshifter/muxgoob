package tools

import (
	"context"
	"errors"
)

type admissionKey struct{}

// WithAdmission attaches a host-owned, re-evaluated policy to a tool workflow.
// Neither the model nor a tool argument can supply this function.
func WithAdmission(ctx context.Context, check func(context.Context) bool) context.Context {
	return context.WithValue(ctx, admissionKey{}, check)
}
func checkAdmission(ctx context.Context) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	if check, ok := ctx.Value(admissionKey{}).(func(context.Context) bool); ok && !check(ctx) {
		return errors.New("chat access revoked")
	}
	return nil
}
