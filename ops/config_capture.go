package ops

import (
	"context"
	"strings"

	"github.com/gatework/netops/v2/capture"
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
