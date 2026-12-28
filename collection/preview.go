package collection

import (
	"encoding/json"
	"errors"

	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
)

// Synchronous admission limits are shared by cross-domain CLI reads and
// authenticated MCP projections. Providers may impose stricter limits.
const (
	MaxSyncTargets  = 64
	MaxSyncParallel = 8
)

// Preview contains only fields needed for admission. InventorySize is
// the actual publication parent size for providers with a fleet guard.
type Preview struct {
	Targets       []device.Device
	Dimensions    []string
	InventorySize int
}

// DecodePreview reads the two provider result layouts. A pending dynamic
// inventory is never an executable plan. The caller must still bind the
// preview to its inventory and check authorization before execution.
func DecodePreview(doc map[string]any) (Preview, error) {
	var result struct {
		InventorySize int             `json:"inventory_size"`
		Targets       []device.Device `json:"targets"`
		Devices       []struct {
			Device      device.Device `json:"device"`
			Status      string        `json:"status"`
			Unsupported []string      `json:"unsupported"`
		} `json:"devices"`
		Dimensions []string `json:"dimensions"`
		Pending    bool     `json:"dynamic_pending"`
		Plan       struct {
			Dimensions []string `json:"dimensions"`
			Requested  []string `json:"requested_dimensions"`
		} `json:"plan"`
	}
	if doc["status"] != "ok" {
		// Recognize only the public machine code, never surface provider text.
		var issues []struct {
			Code string `json:"code"`
		}
		if raw, err := json.Marshal(doc["issues"]); err == nil && json.Unmarshal(raw, &issues) == nil {
			for _, issue := range issues {
				if issue.Code == string(failure.CodeUnsupported) {
					return Preview{}, failure.New(failure.CodeUnsupported, "collection preview")
				}
			}
		}
		return Preview{}, errors.New("collection: preview unavailable")
	}
	body, err := json.Marshal(doc["result"])
	if err != nil || json.Unmarshal(body, &result) != nil || result.Pending ||
		(len(result.Targets) == 0) == (len(result.Devices) == 0) {
		return Preview{}, errors.New("collection: incomplete or ambiguous preview")
	}
	targets := result.Targets
	for _, row := range result.Devices {
		if row.Status == "unsupported" || len(row.Unsupported) > 0 {
			return Preview{}, failure.New(failure.CodeUnsupported, "collection preview")
		}
		targets = append(targets, row.Device)
	}
	seen := make(map[string]bool, len(targets))
	for _, d := range targets {
		if d.Validate() != nil || seen[d.Mgmt.String()] {
			return Preview{}, errors.New("collection: invalid or duplicate target")
		}
		seen[d.Mgmt.String()] = true
	}
	dims := result.Dimensions
	if len(dims) == 0 {
		dims = result.Plan.Dimensions
	}
	if len(dims) == 0 {
		dims = result.Plan.Requested
	}
	if len(dims) == 0 {
		dims = []string{"all"}
	}
	return Preview{Targets: targets, Dimensions: dims, InventorySize: result.InventorySize}, nil
}
