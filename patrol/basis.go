package patrol

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/gatework/netops/v2/operator"
)

const (
	basisHelp = "沿用原复核动作的判定依据，须同时指定前后批次和对象标识。省略时按当前条件重评"
	pinHelp   = "仅与工单 case 一起使用，格式为模块=前批,后批,64位小写十六进制对象标识[,basis]。最多六个，只读取列出的对象"
	caseHelp  = "工单与模块、前后批次、Fabric 区域互斥。工单可用 pins 分别固定各对象"
)

// EvaluationTime is only for rules depending on a schedule. Freshness, future
// checks and authorization always use Now and the caller's current scope.
func (q Query) EvaluationTime() time.Time {
	if !q.decisionAt.IsZero() {
		return q.decisionAt
	}
	return q.Now
}

func acceptsBasis(module string) bool {
	return module == "netops" || module == "bam" || module == "firemon"
}

func bindPin(q *Query, pin reviewPin) error {
	q.Before, q.After, q.SubjectKey, q.basis = pin.before, pin.after, pin.key, pin.basis
	q.decisionAt = time.Time{}
	if pin.basis == "" {
		return nil
	}
	at, ok := parseBasis(q.Module, pin.basis)
	if !ok || at.After(q.Now) || q.SubjectKey == "" || q.Before == "" || q.After == "" {
		return operator.ErrArguments
	}
	q.decisionAt = at
	return nil
}

func parseBasis(module, s string) (time.Time, bool) {
	fields := strings.Split(s, "/")
	if len(fields) != 3 || fields[0] != "v1" || !validKey(fields[2]) {
		return time.Time{}, false
	}
	switch module {
	case "bam":
		return time.Time{}, fields[1] == "-"
	case "firemon":
		at, err := time.Parse(time.RFC3339Nano, fields[1])
		return at, err == nil && !at.IsZero() && at.UTC().Format(time.RFC3339Nano) == fields[1]
	default:
		return time.Time{}, false
	}
}

func validKey(key string) bool {
	if len(key) != 64 || strings.ToLower(key) != key {
		return false
	}
	_, err := hex.DecodeString(key)
	return err == nil
}

// The token compares the rule inputs on replay. It neither grants access nor
// stores the raw watch list. A personal CLI hash is a consistency check only.
func (i Item) reviewBasis(ctx context.Context, q Query, key string) string {
	if i.EvaluatedAt.After(q.Now) || i.DecisionInputs == "" || q.Before == "" || q.After == "" || key == "" {
		return ""
	}
	clock := "-"
	if !i.EvaluatedAt.IsZero() {
		clock = i.EvaluatedAt.UTC().Format(time.RFC3339Nano)
	}
	data, _ := json.Marshal([]string{"basis.v1", q.Environment, q.Module, key, q.Before, q.After, clock, i.DecisionInputs, i.Severity})
	if q.Assistant {
		caller, _ := operator.CallerFrom(ctx)
		if len(caller.Key) != sha256.Size || caller.Environment != q.Environment {
			return ""
		}
		h := hmac.New(sha256.New, caller.Key)
		h.Write(data)
		return fmt.Sprintf("v1/%s/%x", clock, h.Sum(nil))
	}
	return fmt.Sprintf("v1/%s/%x", clock, sha256.Sum256(data))
}

// Apply the guard before exposing any row recomputed under a different basis.
// Missing watches and grant changes are already handled by object selection.
func (q Query) checkBasis(ctx context.Context, r Report) bool {
	if q.basis == "" || len(r.Items) == 0 {
		return true
	}
	return len(r.Items) == 1 && !r.Items[0].Unobserved && r.Before == q.Before && r.After == q.After && q.basis == r.Items[0].reviewBasis(ctx, q, q.SubjectKey)
}
