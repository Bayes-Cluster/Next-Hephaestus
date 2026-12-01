package k8s

import (
	"context"
	"errors"
	"time"
)

func rollbackSubmission(ctx context.Context, cause error, remove func(context.Context) error) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return errors.Join(cause, remove(cleanup))
}
