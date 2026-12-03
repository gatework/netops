package bootstrap

import (
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"

	"github.com/joho/godotenv"
)

type credentialSourceKey struct{}

// WithCredentialFile pins a deployment invocation to a separately provisioned
// private credential file. Credentials from the service environment or ordinary
// read profile cannot supplement this source.
func WithCredentialFile(ctx context.Context, path string) (context.Context, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("bootstrap: deployment credentials require an absolute file path")
	}
	env, err := readDeploymentCredentials(ctx, path)
	if err != nil {
		return nil, err
	}
	// Managed writes may include sensitive configuration. Only the native receipt is retained.
	env["EXPECT_RECORD"] = "off"
	return context.WithValue(ctx, credentialSourceKey{}, env), nil
}

// PinnedCredentials returns a private copy of this invocation's credential source.
func PinnedCredentials(ctx context.Context) (map[string]string, bool) {
	env, ok := ctx.Value(credentialSourceKey{}).(map[string]string)
	return maps.Clone(env), ok
}

func readDeploymentCredentials(ctx context.Context, path string) (env map[string]string, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("bootstrap: deployment credential file unavailable")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("bootstrap: deployment credential file unavailable")
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) || !opened.Mode().IsRegular() || opened.Mode().Perm()&0o077 != 0 || opened.Size() > MaxFileBytes {
		return nil, errors.New("bootstrap: deployment credential file changed")
	}
	body, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if err != nil || len(body) > MaxFileBytes {
		return nil, errors.New("bootstrap: deployment credential file unreadable")
	}
	env, err = godotenv.UnmarshalBytes(body)
	if err != nil || len(env) == 0 {
		return nil, errors.New("bootstrap: deployment credential file invalid")
	}
	return env, nil
}
