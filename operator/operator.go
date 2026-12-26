// Package operator describes typed operator tasks exposed by a linked Go module.
package operator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/budget"
	"github.com/gatework/netops/failure"
	"github.com/gatework/netops/term"
)

// Operation binds a stable ID and public data contract to an in-process handler.
type Operation struct {
	catalogScope                    func(context.Context, []Operation) context.Context
	handoffOperands                 []HandoffOperand
	handoffRequired                 []string
	binding                         *binding
	declarationErr                  error
	managedRunner                   Runner
	managed                         *managedChange
	managedPermission, managedScope string
	addressSelection                bool
	Usage                           string                                                        `json:"usage,omitempty"`
	ID                              string                                                        `json:"id"`
	Description                     string                                                        `json:"description"`
	Effect                          string                                                        `json:"effect"`
	Route                           []string                                                      `json:"route"`
	Aliases                         []string                                                      `json:"aliases,omitempty"`
	InputSchema                     map[string]any                                                `json:"input_schema"`
	OutputSchema                    map[string]any                                                `json:"output_schema"`
	Invoke                          func(context.Context, map[string]any) (map[string]any, error) `json:"-"`
}

// Route declares the subset of a command's parameters available to programmatic
// callers. Other flags, including scripts, credentials and output paths, cannot
// be supplied. Fixed flags are supplied by the module, never by the caller.
type Route struct {
	Path     string
	Action   string
	Effect   string
	Operands string // required string properties in positional order
	Tail     string // optional additional positional string values after Operands
	Flags    string // property names matching flags, separated by spaces
	Required string // required flag properties
	Fixed    []string
}

// Runner executes a fresh in-process invocation with isolated I/O.
type Runner func(context.Context, []string, io.Writer, io.Writer) int

// Catalog walks the module's actual command tree. Operations with no linked
// data contract are discoverable with their exact CLI route for human handoff.
func Catalog(root *cobra.Command, run Runner, routes []Route) []Operation {
	declarationErr := checkRoutes(root, routes)
	specs := make(map[string][]Route)
	for _, r := range routes {
		specs[r.Path] = append(specs[r.Path], r)
	}
	var ops []Operation
	var walk func(*cobra.Command, string)
	walk = func(cmd *cobra.Command, path string) {
		if cmd.Name() == "help" || cmd.Name() == "completion" {
			return
		}
		rules, declared := specs[path]
		if !declared && path != "" && cmd.Runnable() && (!cmd.HasSubCommands() || cmd.Use != cmd.Name()) {
			rules = []Route{{Path: path, Effect: "operator_cli"}}
		}
		for _, r := range rules {
			ops = append(ops, bind(cmd, run, r))
		}
		for _, child := range cmd.Commands() {
			name := strings.TrimPrefix(path+"."+child.Name(), ".")
			walk(child, name)
		}
	}
	walk(root, "")
	if declarationErr != nil {
		if len(ops) == 0 {
			ops = []Operation{{}}
		}
		for i := range ops {
			ops[i].declarationErr = declarationErr
		}
	}
	return ops
}

var safeID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$`)
var attemptID = regexp.MustCompile(`^[a-f0-9]{32}$`)
var digest = regexp.MustCompile(`^[a-f0-9]{64}$`)

type boundFlag struct{ name, kind string }

// binding contains only immutable data captured from Cobra during discovery.
// Handlers execute concurrently using a new command tree for each invocation.
type binding struct {
	command            []string
	fixed              []string
	flags              []boundFlag
	operands, required []string
	tail               string
	fields             map[string]any
	changeAction, id   string
}

func bind(cmd *cobra.Command, run Runner, r Route) Operation {
	path := strings.Fields(cmd.CommandPath())
	id := strings.Join(path, ".")
	route := slices.Clone(path)
	b := binding{command: slices.Clone(path[1:]), fixed: slices.Clone(r.Fixed), operands: strings.Fields(r.Operands), fields: map[string]any{}}
	if r.Action != "" {
		id += "." + r.Action
		if cmd.Name() == "change" {
			b.changeAction = r.Action
			route = append(route, "--"+r.Action)
		} else {
			route = append(route, r.Fixed...)
		}
	}
	b.id = id
	b.tail = r.Tail
	if r.Effect == "read" && cmd.Flag("offline") != nil && b.changeAction == "" {
		b.fixed = append(b.fixed, "--offline")
	}
	b.declare(cmd, r)
	op := Operation{binding: &b, ID: id, Usage: cmd.UseLine(), Effect: r.Effect, Route: route, Aliases: slices.Clone(cmd.Aliases), Description: cmd.Short, OutputSchema: ResultSchema()}
	if r.Effect == "operator_cli" {
		op.OutputSchema = HandoffSchema()
	}
	// The binding checks native argument names even after providers edit
	// the public schema. Keep its set of names private.
	op.InputSchema = map[string]any{"type": "object", "properties": maps.Clone(b.fields), "additionalProperties": false}
	if len(b.required) > 0 {
		op.InputSchema["required"] = slices.Clone(b.required)
	}
	op.Invoke = func(ctx context.Context, input map[string]any) (map[string]any, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if r.Effect == "operator_cli" {
			return HandoffWithArguments(op, input), nil
		}
		args, err := b.arguments(input)
		if err != nil {
			return nil, err
		}
		return execute(ctx, run, id, args)
	}
	return op
}

func (b *binding) declare(cmd *cobra.Command, r Route) {
	b.required = append(slices.Clone(b.operands), strings.Fields(r.Required)...)
	for _, name := range b.operands {
		b.fields[name] = b.schema(name, "string", "")
	}
	if b.tail != "" {
		b.fields[b.tail] = parameter("stringArray", "additional positional values")
	}
	names := strings.Fields(r.Flags)
	if r.Effect != "operator_cli" {
		names = append(names, "environment", "select", "exclude")
	}
	for _, name := range names {
		if f := cmd.Flag(name); f != nil {
			kind := f.Value.Type()
			b.flags = append(b.flags, boundFlag{name, kind})
			b.fields[name] = b.schema(name, kind, f.Usage)
		}
	}
	if b.changeAction == "show" || b.changeAction == "verify" {
		b.fields["reference"] = map[string]any{"type": "string", "pattern": "^([a-f0-9]{32}|[a-f0-9]{64})$", "description": "计划或执行回执 ID"}
		b.required = append(b.required, "reference")
	}
}

func (b *binding) format(name string) *regexp.Regexp {
	switch {
	case name == "environment" || name == "batch":
		return safeID
	case name == "snapshot" || b.id == "fabric.diff" && name == "from" || strings.HasSuffix(b.id, ".snapshot.show") && name == "target":
		return digest
	default:
		return nil
	}
}

func (b *binding) schema(name, kind, description string) map[string]any {
	s := parameter(kind, description)
	if re := b.format(name); re != nil {
		s["pattern"] = re.String()
	}
	return s
}

func (b *binding) arguments(input map[string]any) ([]string, error) {
	for k := range input {
		if _, ok := b.fields[k]; !ok {
			return nil, argumentIssue("", "unknown_field")
		}
	}
	for _, k := range b.required {
		if input[k] == nil {
			return nil, argumentIssue(k, "required")
		}
	}
	args := append(slices.Clone(b.command), "--json")
	args = append(args, b.fixed...)
	switch b.changeAction {
	case "verify", "show":
		ref, ok := input["reference"].(string)
		if !ok || !(attemptID.MatchString(ref) || digest.MatchString(ref)) {
			return nil, argumentIssue("reference", "invalid_value")
		}
		args = append(args, "--"+b.changeAction+"="+ref)
	case "plan":
		args = append(args, "--plan")
	}
	for _, f := range b.flags {
		v, ok := input[f.name]
		if !ok {
			continue
		}
		values, err := flagValues(f.name, f.kind, v)
		if err != nil {
			return nil, err
		}
		for _, value := range values {
			if !b.accept(f.name, value) {
				return nil, argumentIssue(f.name, "invalid_value")
			}
			args = append(args, "--"+f.name+"="+value)
		}
	}
	return b.appendOperands(args, input)
}

func (b *binding) appendOperands(args []string, input map[string]any) ([]string, error) {
	if len(b.operands) > 0 {
		args = append(args, "--")
	}
	for _, name := range b.operands {
		val, ok := input[name].(string)
		if !ok || !b.accept(name, val) || strings.HasPrefix(val, "-") {
			return nil, argumentIssue(name, "invalid_value")
		}
		args = append(args, val)
	}
	if b.tail != "" && input[b.tail] != nil {
		vals, err := flagValues(b.tail, "stringArray", input[b.tail])
		if err != nil {
			return nil, err
		}
		for _, s := range vals {
			if strings.HasPrefix(s, "-") {
				return nil, argumentIssue(b.tail, "invalid_value")
			}
		}
		args = append(args, vals...)
	}
	return args, nil
}

func (b *binding) accept(name, value string) bool {
	re := b.format(name)
	return validString(value) && (re == nil || re.MatchString(value))
}

// Handoff describes a human-operated command without starting an operation.
func Handoff(op Operation) map[string]any {
	return result(op.ID, "requires_operator", map[string]any{"cli": slices.Clone(op.Route), "usage": op.Usage}, []any{}, []any{}, []any{map[string]any{"kind": "operator_cli", "route": slices.Clone(op.Route)}})
}

func parameter(typ, description string) map[string]any {
	s := map[string]any{"type": "string"}
	if description != "" {
		s["description"] = description
	}
	switch typ {
	case "bool":
		s["type"] = "boolean"
	case "int", "uint", "int32", "uint32", "int64", "uint64":
		s["type"] = "integer"
	case "stringSlice", "stringArray":
		s["type"] = "array"
		s["items"] = map[string]any{"type": "string"}
		s["minItems"] = 1
		s["maxItems"] = 256
	}
	return s
}

func validString(value string) bool {
	return value != "" && len(value) <= 4096 && !strings.ContainsAny(value, "\x00\r\n")
}

func flagValues(name, typ string, value any) ([]string, error) {
	invalid := argumentIssue(name, "invalid_value")
	switch typ {
	case "bool":
		if v, ok := value.(bool); ok {
			return []string{strconv.FormatBool(v)}, nil
		}
	case "int", "uint", "int32", "uint32", "int64", "uint64":
		s, ok := integer(value)
		if ok {
			return []string{s}, nil
		}
	case "stringArray", "stringSlice":
		var values []string
		switch v := value.(type) {
		case []string:
			values = v
		case []any:
			for _, i := range v {
				s, ok := i.(string)
				if !ok {
					return nil, invalid
				}
				values = append(values, s)
			}
		default:
			return nil, invalid
		}
		if len(values) > 256 || len(values) == 0 {
			return nil, invalid
		}
		for _, s := range values {
			if !validString(s) {
				return nil, invalid
			}
		}
		return values, nil
	default:
		v, ok := value.(string)
		if ok && validString(v) {
			return []string{v}, nil
		}
	}
	return nil, invalid
}

func integer(value any) (string, bool) {
	var n int64
	switch v := value.(type) {
	case int:
		n = int64(v)
	case int64:
		n = v
	case json.Number:
		i, err := v.Int64()
		if err != nil {
			return "", false
		}
		n = i
	case float64:
		if v != math.Trunc(v) || v < math.MinInt32 || v > math.MaxInt32 {
			return "", false
		}
		n = int64(v)
	default:
		return "", false
	}
	return strconv.FormatInt(n, 10), n >= math.MinInt32 && n <= math.MaxInt32
}

// ResultSchema describes the common result contract.
func ResultSchema() map[string]any {
	return map[string]any{"type": "object", "required": []string{"schema", "status", "result", "evidence", "issues", "next_actions"}, "properties": map[string]any{
		"schema": map[string]any{"type": "string"}, "status": map[string]any{"type": "string"}, "result": map[string]any{}, "evidence": map[string]any{}, "issues": map[string]any{"type": "array"}, "next_actions": map[string]any{"type": "array"},
	}}
}

func result(id, status string, value, evidence, issues, next any) map[string]any {
	return map[string]any{"schema": id + ".v1", "status": status, "result": value, "evidence": evidence, "issues": issues, "next_actions": next}
}

type limitedBuffer struct {
	data  bytes.Buffer
	limit int64
	err   error
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.err != nil || int64(len(p)) > b.limit-int64(b.data.Len()) {
		b.err = failure.New(failure.CodeLimit, "operator").Because("result_budget")
		return 0, b.err
	}
	return b.data.Write(p)
}

func execute(ctx context.Context, run Runner, id string, args []string) (map[string]any, error) {
	if run == nil {
		return nil, fmt.Errorf("%s has no runner", id)
	}
	out := limitedBuffer{limit: 32 << 20}
	if b := budget.FromContext(ctx); b != nil {
		out.limit = min(out.limit, b.ResultRemaining())
	}
	code := run(ctx, args, &out, io.Discard)
	if out.err != nil {
		return nil, out.err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var doc struct {
		Schema      string
		Status      string
		Evidence    json.RawMessage
		Issues      []any
		NextActions []any `json:"next_actions"`
		Result      json.RawMessage
		Freshness   json.RawMessage
	}
	err := json.Unmarshal(out.data.Bytes(), &doc)
	if err != nil || doc.Result == nil || doc.Schema == "" {
		return nil, fmt.Errorf("%s returned an invalid result document", id)
	}
	status := term.OutcomeStatus(code)
	if doc.Status != "" && doc.Status != "unreported" && (code == 0 || status == doc.Status) {
		status = doc.Status
	}
	issues := doc.Issues
	if issues == nil {
		issues = []any{}
	}
	if code != 0 && len(issues) == 0 {
		issues = append(issues, map[string]any{"code": status, "exit_code": code})
	}
	if doc.NextActions != nil && len(doc.Evidence) > 0 {
		return result(id, status, doc.Result, doc.Evidence, issues, doc.NextActions), nil
	}
	var e any = []any{}
	var next []any
	if len(doc.Freshness) > 0 && string(doc.Freshness) != "null" {
		e = doc.Freshness
		var action struct {
			Next map[string]any `json:"next_action"`
		}
		if json.Unmarshal(doc.Freshness, &action) == nil && action.Next != nil {
			next = append(next, action.Next)
		}
	}
	if next == nil {
		next = []any{}
	}
	return result(id, status, doc.Result, e, issues, next), nil
}
