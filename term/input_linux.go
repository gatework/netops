package term

import "golang.org/x/sys/unix"

const (
	getAttr   = unix.TCGETS
	setAttr   = unix.TCSETS
	flushAttr = unix.TCSETSF
)
