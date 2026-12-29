package operator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/inventory"
	"github.com/gatework/netops/v2/store/journal"
)

// ReviewPlanFunc reads the immutable review, inventory targets, and requested action.
type ReviewPlanFunc = func(context.Context, string) (string, []device.Device, string, error)

// ExecutePlanFunc checks the reviewed digest and persists a native receipt before delivery.
type ExecutePlanFunc = func(context.Context, string, string, string, func(string) error) (string, string, error)

type managedChange struct {
	rollback bool
	review   ReviewPlanFunc
	execute  ExecutePlanFunc
}

// ManagedChange returns nil callbacks for ordinary operations. The registry
// always treats the original operator_cli operation as a human handoff.
func (op Operation) ManagedChange() (ReviewPlanFunc, ExecutePlanFunc) {
	if op.managed == nil {
		return nil, nil
	}
	return op.managed.review, op.managed.execute
}

// WithManagedRunner attaches a native change implementation which a serving
// process must explicitly bind to one environment.
func (op Operation) WithManagedRunner(run Runner) Operation {
	op.managedRunner = run
	return op
}

// ManagedChangeForEnvironment binds a transport-independent provider's native
// runner to the serving environment. It never changes the shared catalog.
func (op Operation) ManagedChangeForEnvironment(environment, _ string) (ReviewPlanFunc, ExecutePlanFunc) {
	if op.managedRunner == nil {
		return nil, nil
	}
	module, _, _ := strings.Cut(op.ID, ".")
	return BindManagedChange([]Operation{op}, module, environment, op.managedRunner)[0].ManagedChange()
}

type reviewKey struct{}
type actorKey struct{}

type capturedReview struct {
	reference string
	body      string
	action    string
	devices   []device.Device
}

// WithManagedActor carries the authenticated principal into native planning,
// receipt and execution code. It does not grant any operation or device access.
// Transports must obtain actor from authenticated state, never tool arguments.
func WithManagedActor(ctx context.Context, actor string) context.Context {
	return context.WithValue(ctx, actorKey{}, actor)
}

// ManagedActor identifies the authenticated actor at the native execution layer.
func ManagedActor(ctx context.Context) string {
	actor, _ := ctx.Value(actorKey{}).(string)
	return actor
}

// ReviewingChange identifies an in-process independent review request.
func ReviewingChange(ctx context.Context) bool {
	_, ok := ctx.Value(reviewKey{}).(*capturedReview)
	return ok
}

// ReviewChange captures the plan inspected by the provider. JSON rendering
// escapes controls and supplies a stable representation for the confirmation.
func ReviewChange(ctx context.Context, reference string, targets []device.Device, action string, plan any) error {
	r, ok := ctx.Value(reviewKey{}).(*capturedReview)
	if !ok || reference != r.reference || len(targets) == 0 || r.body != "" || (action != "deploy" && action != "rollback") {
		return errors.New("operator: invalid managed review")
	}
	body, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return err
	}
	r.body, r.devices, r.action = string(body), slices.Clone(targets), action
	return nil
}

// BindManagedChange installs a provider's native digest-addressed change
// path on the environment-bound HTTP catalog. Unconfigured environments
// have no authority to deploy.
func BindManagedChange(ops []Operation, module, environment string, run Runner, additionalActions ...string) []Operation {
	ops = slices.Clone(ops)
	r := boundRunner{environment, run}
	for i := range ops {
		if ops[i].ID == module+".change.apply" && ops[i].Effect == "operator_cli" {
			ops[i].managed = nil
			if strings.TrimSpace(environment) == "" || run == nil {
				continue
			}
			ops[i].managed = &managedChange{review: r.review, execute: r.execute, rollback: slices.Contains(additionalActions, "rollback")}
		}
	}
	return ops
}

type boundRunner struct {
	environment string
	run         Runner
}

func (runner boundRunner) execute(ctx context.Context, ref, actor, expected string, record func(string) error) (string, string, error) {
	if actor == "" || record == nil || !evidence.Digest(ref).Valid() {
		return "", "failed", errors.New("operator: invalid execution authorization")
	}
	review, ds, action, err := runner.review(ctx, ref)
	if err != nil {
		return "", "failed", err
	}
	raw, err := json.Marshal(struct {
		Review  string
		Targets []device.Device
		Action  string
	}{review, ds, action})
	sum := sha256.Sum256(raw)
	if err != nil || expected != hex.EncodeToString(sum[:]) {
		return "", "failed", errors.New("operator: confirmed review changed")
	}
	ctx, err = bootstrap.WithCredentialFile(ctx, os.Getenv("GATEWORK_DEPLOY_ENV_FILE"))
	if err != nil {
		return "", "failed", err
	}
	ctx = WithManagedActor(ctx, actor)
	var attempt string
	ctx = journal.WithAttemptObserver(ctx, ref, func(id string) error {
		if attempt != "" {
			return errors.New("operator: repeated attempt")
		}
		if err := record(id); err != nil {
			return err
		}
		attempt = id
		return nil
	})
	code := runner.run(ctx, []string{"change", "--environment=" + runner.environment, "--apply=" + ref, "--confirm=" + ref, "--json"}, io.Discard, io.Discard)
	if attempt == "" {
		return "", "failed", errors.New("operator: no admitted device execution")
	}
	if code != 0 {
		return attempt, "unconfirmed", errors.New("operator: verify native execution receipt")
	}
	return attempt, "completed", nil
}

func (runner boundRunner) review(ctx context.Context, ref string) (string, []device.Device, string, error) {
	if !evidence.Digest(ref).Valid() {
		return "", nil, "", errors.New("operator: invalid managed plan reference")
	}
	r := capturedReview{reference: ref}
	capture := context.WithValue(ctx, reviewKey{}, &r)
	if runner.run(capture, []string{"change", "--environment=" + runner.environment, "--show=" + ref, "--json"}, io.Discard, io.Discard) != 0 || r.body == "" {
		return "", nil, "", errors.New("operator: native plan unavailable for managed execution")
	}
	home, _ := os.UserHomeDir()
	layout := bootstrap.Env{Home: home, Environ: bootstrap.Environ(os.Environ())}
	profile, err := layout.ReadEnvironment(ctx, runner.environment, "")
	if err != nil || profile == nil || profile.Name != runner.environment {
		return "", nil, "", errors.New("operator: environment unavailable")
	}
	inv, err := inventory.ReadFile(ctx, profile.Inventory)
	if err != nil {
		return "", nil, "", errors.New("operator: inventory unavailable")
	}
	var ds []device.Device
	for _, target := range r.devices {
		d, found := inv.ByAddr(target.Mgmt)
		if !found || target.ID == "" || target.ID != d.ID || target.Platform != d.Platform {
			return "", nil, "", errors.New("operator: plan target outside inventory")
		}
		ds = append(ds, d)
	}
	slices.SortFunc(ds, device.Compare)
	return r.body, slices.CompactFunc(ds, func(a, b device.Device) bool { return a.ID == b.ID }), r.action, nil
}
