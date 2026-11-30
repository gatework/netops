//go:build darwin || linux

package term

import (
	"context"
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func unsupportedTerminal(err error) bool {
	return errors.Is(err, unix.ENOTTY) || errors.Is(err, unix.ENODEV) || errors.Is(err, unix.ENOTSUP)
}

type inputKey struct{}

type quietInput struct {
	file         *os.File
	saved, quiet unix.Termios
}

func (q *quietInput) set(request uint, state *unix.Termios) error {
	return unix.IoctlSetTermios(int(q.file.Fd()), request, state)
}

// quietInputMode suppresses foreground terminal echo until restore is called.
// Pass the returned context to ConfirmContext to enable normal prompt input.
// Redirected input and terminals owned by another process group are untouched.
func quietInputMode(ctx context.Context, file *os.File) (context.Context, func() error, error) {
	fd := int(file.Fd())
	// Probe the line discipline first. For example, Darwin's /dev/null is
	// a character device but does not implement terminal ioctls.
	saved, err := unix.IoctlGetTermios(fd, getAttr)
	if unsupportedTerminal(err) {
		return ctx, inputUnchanged, nil
	}
	if err != nil {
		return ctx, nil, err
	}
	group, err := unix.IoctlGetInt(fd, unix.TIOCGPGRP)
	if unsupportedTerminal(err) || (err == nil && group != unix.Getpgrp()) {
		return ctx, inputUnchanged, nil
	}
	if err != nil {
		return ctx, nil, err
	}
	q := &quietInput{file: file, saved: *saved, quiet: *saved}
	q.quiet.Lflag &^= unix.ECHO | unix.ECHONL
	if err := q.set(setAttr, &q.quiet); err != nil {
		return ctx, nil, err
	}
	return context.WithValue(ctx, inputKey{}, q), func() error { return q.set(flushAttr, &q.saved) }, nil
}

func promptInput(ctx context.Context, file *os.File) (func() error, error) {
	q, _ := ctx.Value(inputKey{}).(*quietInput)
	if q == nil || q.file != file {
		return inputUnchanged, nil
	}
	// Discard input typed before the confirmation was visible.
	if err := q.set(flushAttr, &q.saved); err != nil {
		return nil, err
	}
	return func() error { return q.set(flushAttr, &q.quiet) }, nil
}
