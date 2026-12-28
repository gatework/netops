package replay

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"regexp"
	"slices"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/operator"
	"github.com/gatework/netops/v2/store/environment"
)

type object = map[string]any
type scope struct {
	module, name string
	bound        bool
}
type query struct {
	environment.CollectionRef
	path, changesRoot string
	Revision          string   `json:"revision"`
	Before            string   `json:"before"`
	DeviceKey         string   `json:"device_key"`
	Table             string   `json:"table"`
	Limit             int      `json:"limit"`
	Offset            int      `json:"offset"`
	Select            []string `json:"select"`
	Exclude           []string `json:"exclude"`
	Dimension         []string `json:"dimension"`
}

func identifier() object {
	return object{"type": "string", "pattern": "^[A-Za-z0-9][A-Za-z0-9._:-]{0,159}$"}
}
func limitSchema() object {
	return object{"type": "integer", "minimum": 1, "maximum": 100, "default": 50}
}

func (s scope) resolve(ctx context.Context, action string, input object) (query, error) {
	var q query
	if operator.DeviceAuthorization(ctx) != nil {
		caller, ok := operator.CallerFrom(ctx)
		if action != "collections" || !s.bound || !ok || !caller.Managed || caller.Environment != cmp.Or(s.name, "default") {
			return q, operator.ErrDenied
		}
	}
	raw, err := json.Marshal(input)
	if err != nil || json.Unmarshal(raw, &q) != nil || s.bound && q.Environment != "" {
		return q, operator.ErrArguments
	}
	if action == "current" && q.Offset > 0 && q.Revision == "" {
		return q, operator.ErrArguments
	}
	q.Limit = cmp.Or(q.Limit, 50)
	q.Module = s.module
	// Service accounts can supply explicit roots without a home directory.
	home, _ := os.UserHomeDir()
	env := bootstrap.Env{App: s.module, Home: home, Environ: bootstrap.Environ(os.Environ())}
	if s.bound {
		q.Environment = cmp.Or(s.name, "default")
	} else {
		q.Environment, _, _, err = env.ApplicationEnvironment(ctx, q.Environment)
		if err != nil {
			return q, err
		}
	}
	path, err := environment.Path(env.DatabaseTarget(q.Environment), q.Environment)
	q.path, q.changesRoot = path, env.ChangeRoot(q.Environment)
	return q, err
}

var gapCode = regexp.MustCompile("^[a-z][a-z0-9_.-]{0,79}$")

func operation[T any](s scope, action, description, effect string, fields object, required []string, run func(context.Context, query) (T, []string, []string, error)) operator.Operation {
	if !s.bound {
		fields["environment"] = object{"type": "string", "pattern": bootstrap.EnvironmentNamePattern}
	}
	schema := object{"type": "object", "properties": fields, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}
	id := s.module + "." + action
	op := operator.Operation{ID: id, Description: description, Effect: effect, InputSchema: schema, OutputSchema: operator.ResultSchemaFor[T]()}
	validate := operator.InputValidator(schema)
	op.Invoke = func(ctx context.Context, args object) (object, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := validate(args); err != nil {
			return nil, err
		}
		q, err := s.resolve(ctx, action, args)
		if err != nil {
			return nil, err
		}
		result, refs, gaps, err := run(ctx, q)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		switch {
		case errors.Is(err, environment.ErrReplayUnavailable), errors.Is(err, fs.ErrNotExist):
			gaps = []string{"collection_unavailable"}
		case errors.Is(err, environment.ErrUnattestedCommand):
			gaps = []string{"receipt_unverified"}
		case errors.Is(err, environment.ErrGenerationChanged):
			gaps = []string{"collection_changed"}
		case err != nil:
			return nil, err
		}
		status := "ok"
		issues := []object{}
		slices.Sort(gaps)
		for _, code := range slices.Compact(gaps) {
			if !gapCode.MatchString(code) {
				return nil, operator.ErrResult
			}
			status = "partial"
			issues = append(issues, object{"code": code})
		}
		if refs == nil {
			refs = []string{}
		}
		actions := []object{}
		if next, ok := any(result).(continuation); ok {
			for _, item := range next.links(q) {
				if !s.bound {
					item.args["environment"] = q.Environment
				}
				actions = append(actions, object{"operation": q.Module + "." + item.action, "arguments": item.args})
			}
		}
		return object{"schema": id + ".v1", "status": status, "result": result, "issues": issues, "next_actions": actions, "evidence": refs}, nil
	}
	return op
}

type batches struct {
	Environment string                     `json:"environment"`
	Module      string                     `json:"module"`
	Collections []environment.BatchSummary `json:"collections"`
	NextBefore  string                     `json:"next_before,omitempty"`
}
type members struct {
	Environment  string                      `json:"environment"`
	Module       string                      `json:"module"`
	CollectionID string                      `json:"collection_id"`
	Members      []environment.MemberSummary `json:"members"`
	NextOffset   int                         `json:"next_offset,omitempty"`
}

// Operations declares native discovery and refresh against the provider's
// existing collection operation. No command routes or arbitrary flags are exposed.
func Operations(items []operator.Operation, module, name string, bound bool) []operator.Operation {
	s := scope{module, name, bound}
	return []operator.Operation{
		operation(s, "collections", "离线列出采集批次，按完成时间倒序。将 next_before 传给 before 继续。", "read", object{"limit": limitSchema(), "before": identifier()}, nil, listBatches),
		operation(s, "members", "查看固定批次的设备键、采集来源、失败和观测数量。", "read", object{"collection_id": identifier(), "limit": limitSchema(), "offset": object{"type": "integer", "minimum": 0, "maximum": 2147483647}}, []string{"collection_id"}, listMembers),
		RevisionedCurrent(module, name, bound),
		refresh(s, items),
	}
}

func listBatches(ctx context.Context, q query) (batches, []string, []string, error) {
	out := batches{Environment: q.Environment, Module: q.Module, Collections: []environment.BatchSummary{}}
	q.ID = q.Before
	var rows []environment.BatchSummary
	var err error
	if allow := operator.DeviceAuthorization(ctx); allow != nil {
		rows, err = environment.ListScopedBatches(ctx, q.path, q.CollectionRef, q.Limit+1, func(d device.Device) bool { return allow(q.Module, d) })
	} else {
		rows, err = environment.ListBatches(ctx, q.path, q.CollectionRef, q.Limit+1)
	}
	if err != nil {
		return out, nil, nil, err
	}
	if len(rows) > q.Limit {
		rows = rows[:q.Limit]
		out.NextBefore = rows[q.Limit-1].ID
	}
	out.Collections = rows
	return out, nil, nil, nil
}

func listMembers(ctx context.Context, q query) (members, []string, []string, error) {
	out := members{Environment: q.Environment, Module: q.Module, CollectionID: q.ID, Members: []environment.MemberSummary{}}
	rows, err := environment.ListMembers(ctx, q.path, q.CollectionRef, q.Offset, q.Limit+1)
	if err != nil {
		return out, nil, nil, err
	}
	if len(rows) > q.Limit {
		rows = rows[:q.Limit]
		out.NextOffset = q.Offset + q.Limit
	}
	out.Members = rows
	return out, []string{q.ID}, nil, nil
}
