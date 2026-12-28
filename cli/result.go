// Package cli implements shared contracts for Gatework commands.
package cli

import (
	"io"
	"reflect"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/v2/term"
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
	return WriteResult(cmd.OutOrStdout(), resultSchema(cmd), value, freshness)
}

// SetResultSchema sets the wire contract for both successful and early failed results.
func SetResultSchema(cmd *cobra.Command, schema string) {
	if cmd.Annotations == nil {
		cmd.Annotations = map[string]string{}
	}
	cmd.Annotations["gatework.dev/result-schema"] = schema
}

// SetPreviewSchema declares the operation served by --dry-run. It applies
// before command validation, so failed previews cannot look like execution.
func SetPreviewSchema(cmd *cobra.Command, schema string) {
	if cmd.Annotations == nil {
		cmd.Annotations = map[string]string{}
	}
	cmd.Annotations["gatework.dev/preview-schema"] = schema
}

func resultSchema(cmd *cobra.Command) string {
	preview, _ := cmd.Flags().GetBool("dry-run")
	return variantSchema(cmd, preview)
}

func variantSchema(cmd *cobra.Command, preview bool) string {
	schema := cmd.Annotations["gatework.dev/result-schema"]
	if dry := cmd.Annotations["gatework.dev/preview-schema"]; dry != "" && preview && schema != cmd.Root().Name()+".help.v1" {
		return dry
	}
	if schema != "" {
		return schema
	}
	path := strings.ReplaceAll(cmd.CommandPath(), " ", ".")
	if cmd.Name() == "change" {
		// Preserve the selected action even if a later flag failed to parse.
		var action string
		for _, name := range []string{"plan", "show", "apply", "verify"} {
			f := cmd.Flags().Lookup(name)
			if f == nil || !f.Changed || f.Value.String() == "" || (f.Value.Type() == "bool" && f.Value.String() == "false") {
				continue
			}
			if action != "" {
				return path + ".v1"
			}
			action = name
		}
		if action != "" {
			path += "." + action
		}
	}
	return path + ".v1"
}
