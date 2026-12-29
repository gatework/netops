//go:build !linux && !darwin

package environment

import "errors"

func availableBytes(string) (uint64, error) {
	return 0, errors.New("environment: offline compaction requires disk-space checks on Linux or macOS")
}
