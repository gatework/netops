package evidence

import "time"

// ObservedDevice identifies the device and capture interval supporting a judgment.
// A missing lower bound prevents correlating an incomplete observation window.
type ObservedDevice struct {
	FirstObservedAt time.Time `json:"first_observed_at"`
	Evidence        []string  `json:"evidence"`
	DeviceKey       string    `json:"device_key"`
	Name            string    `json:"name"`
	Management      string    `json:"management"`
	ObservedAt      time.Time `json:"observed_at"`
}
