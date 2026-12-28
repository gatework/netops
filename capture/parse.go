package capture

import (
	"cmp"
	"context"
	"errors"

	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/parse"
)

// ParseFailure reports an interruption or resource limit while decoding
// evidence. It returns CodeUnset for nil and ordinary syntax errors so the
// caller can retain its existing domain-specific diagnostic.
func ParseFailure(err error) failure.Code {
	switch {
	case errors.Is(err, context.Canceled):
		return failure.CodeCancelled
	case errors.Is(err, context.DeadlineExceeded):
		return failure.CodeTimeout
	case errors.Is(err, parse.ErrLimit):
		return failure.CodeLimit
	}
	if code := failure.Primary(err); code == failure.CodeCancelled || code == failure.CodeTimeout || code == failure.CodeLimit {
		return code
	}
	return failure.CodeUnset
}

// ParseError wraps a decoder error without disclosing command text. Use a
// static operation label. The cause remains available to errors.Is and As.
func ParseError(op string, err error) error {
	if err == nil {
		return nil
	}
	return failure.Wrap(cmp.Or(ParseFailure(err), failure.CodeInvalid), op, err)
}
