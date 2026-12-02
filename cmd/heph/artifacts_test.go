package main

import (
	"context"
	"testing"

	"github.com/spf13/cobra"
)

func TestArtifactPreRun(t *testing.T) {
	for _, kind := range []string{"dataset", "invalid"} {
		t.Run(kind, func(t *testing.T) {
			root := newRoot()
			root.SetArgs([]string{"artifact", "ls", "--type", kind})
			cmd, _, err := root.Find([]string{"artifact", "ls"})
			if err != nil {
				t.Fatal(err)
			}
			progressInitialized := false
			initProgress := root.PersistentPreRun
			root.PersistentPreRun = func(cmd *cobra.Command, args []string) {
				initProgress(cmd, args)
				progressInitialized = true
			}
			ran := false
			cmd.RunE = func(*cobra.Command, []string) error {
				ran = true
				if !progressInitialized {
					t.Error("root progress hook did not run before artifact command")
				}
				return nil
			}

			err = root.ExecuteContext(context.Background())
			if kind == "invalid" {
				if err == nil || err.Error() != "--type must be dataset or model" || ran {
					t.Fatalf("invalid type: error = %v, command ran = %v", err, ran)
				}
			} else if err != nil || !ran {
				t.Fatalf("valid type: error = %v, command ran = %v", err, ran)
			}
		})
	}
}
