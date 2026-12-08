package authz

import "context"

type castStudyWithheldKey struct{}

func WithCastStudyWithheld(ctx context.Context, why string) context.Context {
	return context.WithValue(ctx, castStudyWithheldKey{}, why)
}

func CastStudyWithheld(ctx context.Context) (string, bool) {
	why, ok := ctx.Value(castStudyWithheldKey{}).(string)
	return why, ok
}
