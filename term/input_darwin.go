package term

import "golang.org/x/sys/unix"

const (
	getAttr   = unix.TIOCGETA
	setAttr   = unix.TIOCSETA
	flushAttr = unix.TIOCSETAF
)
