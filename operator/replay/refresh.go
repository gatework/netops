package replay

import (
	"context"
	"sync"

	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/operator"
)

type refreshKey struct{}

// IsRefresh distinguishes explicit, scoped supplemental reads from an
// operator's normal collection. Permission is checked by the outer registry.
func IsRefresh(ctx context.Context, module string) bool {
	return module != "" && ctx.Value(refreshKey{}) == module
}

type publication struct {
	Environment  string `json:"environment"`
	Module       string `json:"module"`
	CollectionID string `json:"collection_id,omitempty"`
}

func refresh(s scope, items []operator.Operation) operator.Operation {
	var collect operator.Operation
	for _, item := range items {
		if item.ID == s.module+".collect" && item.Effect == "collect" {
			collect = item
			break
		}
	}
	registry := sync.OnceValues(func() (*operator.Registry, error) { return operator.NewRegistry([]operator.Operation{collect}) })
	props, _ := collect.InputSchema["properties"].(object)
	selection := func() object {
		return object{"type": "array", "items": object{"type": "string", "minLength": 1, "maxLength": 4096}, "minItems": 1, "maxItems": 256}
	}
	fields := object{"select": selection(), "exclude": selection()}
	return operation(s, "refresh", "按显式选择器只读补采并发布新批次。不复用已有批次。", "collect", fields, []string{"select"}, func(ctx context.Context, q query) (publication, []string, []string, error) {
		out := publication{Environment: q.Environment, Module: q.Module}
		if _, err := device.ParseSelection(q.Select, q.Exclude); err != nil || len(q.Select) == 0 {
			return out, nil, nil, operator.ErrArguments
		}
		r, err := registry()
		if err != nil {
			return out, nil, nil, err
		}
		args := object{"select": q.Select, "max-age": "0s"}
		if !s.bound {
			args["environment"] = q.Environment
		}
		if len(q.Exclude) > 0 {
			args["exclude"] = q.Exclude
		}
		if _, ok := props["native-only"]; ok {
			args["native-only"] = true
		}
		ctx = context.WithValue(ctx, refreshKey{}, s.module)
		ctx, committed := evidence.TrackCollection(ctx, s.module)
		doc, err := r.Call(ctx, collect.ID, args, operator.Grants{"collect": true})
		var refs, gaps []string
		out.CollectionID = committed()
		if out.CollectionID == "" {
			switch doc["status"] {
			case "invalid":
				return out, nil, nil, operator.ErrArguments
			case "denied":
				return out, nil, nil, operator.ErrDenied
			}
			if err != nil {
				return out, nil, nil, err
			}
			gaps = append(gaps, "publication_unconfirmed")
		} else {
			refs = []string{out.CollectionID}
		}
		if err != nil || doc["status"] != "ok" && doc["status"] != "findings" {
			gaps = append(gaps, "collection_incomplete")
		}
		return out, refs, gaps, nil
	})
}
