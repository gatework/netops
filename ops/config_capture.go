package ops

import (
	"context"

	"github.com/gatework/netops/capture"
	"github.com/gatework/netops/failure"
)

// ConfigCapturer is an optional Session capability for reading a verified
// running configuration with the command responses that produced it. On
// error the responses may include partial evidence, and the text is unusable.
type ConfigCapturer interface {
	ConfigCapture(ctx context.Context) (string, capture.Capture, error)
}

// CaptureConfig requires driver verification and raw responses. It never
// substitutes an ordinary command or a text-only ConfigReader.
func CaptureConfig(ctx context.Context, s Session) (string, capture.Capture, error) {
	reader, ok := s.(ConfigCapturer)
	if !ok {
		return "", capture.Capture{}, failure.New(failure.CodeUnsupported, "read configuration").Because("config_capture_unavailable")
	}
	return reader.ConfigCapture(ctx)
}
