package patrol

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"path/filepath"

	"go.yaml.in/yaml/v3"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/store/disk"
)

// LoadTargets reads a bounded module-local watch list without initializing it.
func LoadTargets[T any](ctx context.Context, q Query) ([]T, error) {
	if q.Module != "bam" && q.Module != "firemon" {
		return nil, bootstrap.FieldError("patrol.module")
	}
	dir := q.Layout.EnvironmentDir(q.Environment)
	if dir == "" {
		return nil, nil
	}
	path := filepath.Join(dir, "config", q.Module, "patrol.yml")
	if err := bootstrap.CheckManagedPath(dir, path); err != nil {
		return nil, err
	}
	data, _, err := disk.ReadFile(ctx, path, 64<<10)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var doc struct {
		Targets []T `yaml:"targets"`
	}
	d := yaml.NewDecoder(bytes.NewReader(data))
	d.KnownFields(true)
	if err = d.Decode(&doc); errors.Is(err, io.EOF) {
		return nil, nil
	}
	if err != nil || len(doc.Targets) > 64 || !errors.Is(d.Decode(new(any)), io.EOF) {
		return nil, errors.Join(bootstrap.ErrConfig, bootstrap.FieldError("patrol.targets"))
	}
	return doc.Targets, nil
}
