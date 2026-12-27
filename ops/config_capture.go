package ops

import (
	"context"
	"strings"

	"github.com/gatework/netops/v2/budget"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
)

// ConfigCapturer is an optional Session capability for reading a verified
// running configuration with the command responses that produced it. On
// error the responses may include partial evidence, and the text is unusable.
type ConfigCapturer interface {
	ConfigCapture(ctx context.Context) (string, capture.Capture, error)
}

// CaptureConfig requires driver verification and raw responses. It never
// substitutes an ordinary command or a text-only configuration reader.
func CaptureConfig(ctx context.Context, s Session) (string, capture.Capture, error) {
	reader, ok := s.(ConfigCapturer)
	if !ok {
		return "", capture.Capture{}, failure.New(failure.CodeUnsupported, "read configuration").Because("config_capture_unavailable")
	}
	text, raw, err := reader.ConfigCapture(ctx)
	if err != nil {
		return "", raw, err
	}
	hasResponse := false
	for _, output := range raw.Outputs {
		if !output.OK() || output.RecordedAt.IsZero() || strings.TrimSpace(output.Command) == "" {
			return "", raw, failure.New(failure.CodeIncomplete, "read configuration").Because("invalid_config_evidence")
		}
		hasResponse = hasResponse || strings.TrimSpace(output.Raw) != ""
	}
	if strings.TrimSpace(text) == "" || !hasResponse {
		return "", raw, failure.New(failure.CodeIncomplete, "read configuration").Because("missing_config_evidence")
	}
	return text, raw, nil
}

// CaptureConfigFor binds a verified configuration procedure to one physical
// session and device. Repeated guard commands remain separate observations.
// Failed attempts can return partial evidence, never usable text.
func CaptureConfigFor(ctx context.Context, d device.Device, s Session) (string, capture.Capture, error) {
	if err := ctx.Err(); err != nil {
		return "", capture.Capture{}, err
	}
	scoped, charge := budget.Track(ctx, d.Mgmt)
	text, raw, err := CaptureConfig(scoped, s)
	raw, err = accountCapture(raw, err, charge)
	raw, err = BindCapture(d, raw, err)
	if err != nil {
		text = ""
	}
	return text, stampCollection(s, raw), err
}
