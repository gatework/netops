package term_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/gatework/netops/term"
)

func TestCommandResultUsesFinalExitAndProvenance(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	w := term.NewCommandOutput(&out)
	err := term.WriteJSON(w, term.Document{Schema: "probe.v1", Result: []string{}, Freshness: map[string]any{"source": "unavailable", "next_action": map[string]any{"operation": "probe.collect"}}})
	if err != nil {
		t.Fatal(err)
	}
	exit := term.ExitError
	w.Finish(&exit)
	var got struct {
		Status   string
		Evidence map[string]any
		Issues   []map[string]any
		Next     []map[string]any `json:"next_actions"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status != "incomplete" || got.Evidence["source"] != "unavailable" || len(got.Issues) != 1 || len(got.Next) != 1 || got.Next[0]["operation"] != "probe.collect" {
		t.Fatalf("result %s", out.Bytes())
	}
}
