//go:build !darwin && !linux

package term

import (
	"context"
	"os"
)

// quietInputMode leaves terminal input unchanged on this platform.
func quietInputMode(ctx context.Context, _ *os.File) (context.Context, func() error, error) {
	return ctx, inputUnchanged, nil
}

func promptInput(context.Context, *os.File) (func() error, error) {
	return inputUnchanged, nil
}
