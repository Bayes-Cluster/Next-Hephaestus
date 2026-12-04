package api

import "context"

type jobUIDKey struct{}
type jobLogGroupKey struct{}

func WithJobLogGroup(ctx context.Context, group string) context.Context {
	return context.WithValue(ctx, jobLogGroupKey{}, group)
}

func JobLogGroup(ctx context.Context) string {
	group, _ := ctx.Value(jobLogGroupKey{}).(string)
	return group
}

func WithExpectedJobUID(ctx context.Context, uid string) context.Context {
	return context.WithValue(ctx, jobUIDKey{}, uid)
}

func ExpectedJobUID(ctx context.Context) string {
	uid, _ := ctx.Value(jobUIDKey{}).(string)
	return uid
}
