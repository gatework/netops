//go:build !unix

package operator

import "os"

func privateIdentityKey(os.FileInfo) bool { return false }
