package environment

import (
	"cmp"
	"context"
	"errors"
	"time"
)

// IndexChange records the owning module after it has durably issued a plan or
// execution receipt. A plan's digest remains stable across repeated reviews.
func IndexChange(ctx context.Context, root, name, module, plan, attempt, state string) (err error) {
	if root == "" {
		return nil
	}
	name = cmp.Or(name, "default")
	path, err := Path(root, name)
	if err != nil {
		return err
	}
	db, err := OpenWriter(ctx, path, name)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	var receipt *Attempt
	if attempt != "" {
		receipt = &Attempt{ID: attempt, Status: state, ObservedAt: time.Now().UTC()}
	}
	return db.SaveChange(ctx, Plan{ID: plan, Module: module, Status: "issued"}, receipt)
}
