package main

import (
	"errors"
	"fmt"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

// exitCodeOf forwards a typed exit status, clamps it to 0-255, and maps a negative code (a
// signal) to 1 like the streaming path does.
func TestExitCodeOf(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
	}{
		{errors.New("plain"), 1},
		{&exitError{code: 7, err: fmt.Errorf("seven")}, 7},
		{&exitError{code: 300, err: fmt.Errorf("too big")}, 255},
		{&exitError{code: -1, err: fmt.Errorf("signal")}, 1},
		{&exitError{code: 0, err: fmt.Errorf("zero")}, 1},
	} {
		if got := exitCodeOf(tc.err); got != tc.want {
			t.Errorf("exitCodeOf(%v) = %d, want %d", tc.err, got, tc.want)
		}
	}
}

// errorMessage carries an api.Error's code next to its message.
func TestErrorMessage(t *testing.T) {
	detail := api.Error{Code: "INVALID_ARGUMENT", Message: "invalid resource name"}
	got := errorMessage(detail)
	if got["code"] != "INVALID_ARGUMENT" || got["message"] != "invalid resource name" {
		t.Fatalf("errorMessage(api.Error) = %v", got)
	}
	plain := errorMessage(errors.New("boom"))
	if plain["code"] != "" || plain["message"] != "boom" {
		t.Fatalf("errorMessage(plain) = %v", plain)
	}
}
