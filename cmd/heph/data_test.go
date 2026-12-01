package main

import (
	"context"
	"errors"
	"testing"
)

func TestTransferRetry(t *testing.T) {
	fail := errors.New("transfer failed")
	attempts := 0
	size, err := retryTransfer(t.Context(), func(context.Context) (int64, error) {
		attempts++
		if attempts == 1 {
			return 0, transientTransferError{fail}
		}
		return 12, nil
	})
	if err != nil || size != 12 || attempts != 2 {
		t.Fatalf("retry returned size=%d err=%v attempts=%d", size, err, attempts)
	}
	attempts = 0
	_, err = retryTransfer(t.Context(), func(context.Context) (int64, error) {
		attempts++
		return 0, fail
	})
	if !errors.Is(err, fail) || attempts != 1 {
		t.Fatalf("permanent failure returned err=%v attempts=%d", err, attempts)
	}
}
