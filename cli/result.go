// Package cli implements shared contracts for Gatework commands.
package cli

import (
	"io"
	"reflect"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/term"
)

// WriteResult emits one versioned result with optional cache provenance.
func WriteResult(out io.Writer, schema string, result, freshness any) error {
	value := reflect.ValueOf(result)
	if value.Kind() == reflect.Slice && value.IsNil() && value.Type().Elem().Kind() != reflect.Uint8 {
		result = reflect.MakeSlice(value.Type(), 0, 0).Interface()
	}
	return term.WriteJSON(out, term.Document{
		Schema: schema, Generated: time.Now().UTC(), Result: result, Freshness: freshness,
	})
}

// Invocation tracks the selected command during one execution.
type Invocation struct{ command *cobra.Command }

// WriteResult emits the active command's versioned document.
func (run *Invocation) WriteResult(value, freshness any) error {
	return WriteCommandResult(run.command, value, freshness)
}

// WriteCommandResult derives a stable schema name from the canonical command path.
func WriteCommandResult(cmd *cobra.Command, value, freshness any) error {
	return WriteResult(cmd.OutOrStdout(), strings.ReplaceAll(cmd.CommandPath(), " ", ".")+".v1", value, freshness)
}
