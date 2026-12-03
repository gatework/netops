package operator

import (
	"context"
	"maps"
	"slices"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// HandoffOperand describes one native positional parameter. InsteadOf permits
// a flag (e.g. a file) to supply the same required input.
type HandoffOperand struct {
	Name               string
	Optional, Multiple bool
	InsteadOf          string
	Values             []string
}

// WithHandoffInputs binds safe public flags and positional arguments for a
// human-operated command. An empty invocation remains useful for discovery.
func (op Operation) WithHandoffInputs(cmd *cobra.Command, operands []HandoffOperand, allowFlag func(*pflag.Flag) bool) Operation {
	op.handoffOperands = slices.Clone(operands)
	original, _ := op.InputSchema["properties"].(map[string]any)
	fields := maps.Clone(original)
	op.InputSchema = maps.Clone(op.InputSchema)
	op.InputSchema["properties"] = fields
	for _, p := range operands {
		shape := map[string]any{"type": "string", "minLength": 1, "maxLength": 4096, "pattern": "^[^\x00\\r\\n]+$"}
		if len(p.Values) > 0 {
			shape["enum"] = p.Values
		}
		if p.Multiple {
			shape = map[string]any{"type": "array", "minItems": 1, "maxItems": 256, "items": shape}
		}
		fields[p.Name] = shape
	}
	cmd.InheritedFlags()
	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		if f.Hidden || !allowFlag(f) {
			return
		}
		shape := parameter(f.Value.Type(), f.Usage)
		shape["x-gatework-cli-flag"] = f.Name
		if f.Value.Type() == "int64Slice" {
			shape = map[string]any{"type": "array", "minItems": 1, "maxItems": 256, "items": map[string]any{"type": "integer"}, "description": f.Usage, "x-gatework-cli-flag": f.Name}
		}
		fields[f.Name] = shape
		if _, required := f.Annotations[cobra.BashCompOneRequiredFlag]; required {
			op.handoffRequired = append(op.handoffRequired, f.Name)
		}
	})
	op.Invoke = func(ctx context.Context, args map[string]any) (map[string]any, error) {
		return HandoffWithArguments(op, args), ctx.Err()
	}
	return op
}

func (op Operation) handoffTail(input map[string]any) (tail, missing []string) {
	for _, p := range op.handoffOperands {
		switch v := input[p.Name].(type) {
		case string:
			tail = append(tail, v)
		case []string:
			tail = append(tail, v...)
		case []any:
			for _, item := range v {
				if word, ok := item.(string); ok {
					tail = append(tail, word)
				}
			}
		default:
			if !p.Optional && (p.InsteadOf == "" || input[p.InsteadOf] == nil) {
				missing = append(missing, p.Name)
			}
		}
	}
	for _, f := range op.handoffRequired {
		if _, found := input[f]; !found {
			missing = append(missing, f)
		}
	}
	return tail, missing
}
