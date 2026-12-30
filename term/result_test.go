package term_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/gatework/netops/v2/term"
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
	if got.Status != "partial" || got.Evidence["source"] != "unavailable" || len(got.Issues) != 1 || len(got.Next) != 1 || got.Next[0]["operation"] != "probe.collect" {
		t.Fatalf("result %s", out.Bytes())
	}
}

type panickingResult struct{}

func (panickingResult) MarshalJSON() ([]byte, error) { panic("private details") }

func TestEncodingFailureProducesSingleSafeResult(t *testing.T) {
	t.Parallel()
	for _, result := range []any{make(chan int), panickingResult{}} {
		for _, sent := range []bool{false, true} {
			var buf bytes.Buffer
			w := term.NewCommandOutput(&buf)
			if sent {
				w.MarkSent()
			}
			if err := term.WriteJSON(w, term.Document{Schema: "probe.v2", Result: result}); err != nil {
				t.Fatal(err)
			}
			rc := term.ExitOK
			w.Finish(&rc)
			var doc struct {
				Status  string
				Version int `json:"result_version"`
				Issues  []term.Issue
			}
			want := "failed"
			if sent {
				want = "needs_review"
			}
			if json.Unmarshal(buf.Bytes(), &doc) != nil || doc.Status != want || doc.Version != 2 || rc != term.ExitStatus(want) || len(doc.Issues) != 1 || doc.Issues[0].Code != "invalid_result" {
				t.Fatalf("rc=%d %s", rc, buf.String())
			}
		}
	}
}

type oversizedResult struct{}

func (oversizedResult) ResultLimitAction() map[string]any {
	return map[string]any{"kind": "local_export"}
}

type limitedSink struct{ bytes.Buffer }

func (sink *limitedSink) WriteOutcome(doc map[string]any) error {
	if doc["result"] != nil {
		return term.ErrResultLimit
	}
	return term.WriteOutcome(&sink.Buffer, doc)
}
func TestLimitActionOnlyBeforeDelivery(t *testing.T) {
	t.Parallel()
	for _, sent := range []bool{true, false} {
		var sink limitedSink
		w := term.NewCommandOutput(&sink)
		if sent {
			w.MarkSent()
		}
		if err := w.WriteDocument(term.Document{Schema: "probe.v1", Result: oversizedResult{}}); err != nil {
			t.Fatal(err)
		}
		code := 0
		w.Finish(&code)
		if code == 0 || !json.Valid(sink.Bytes()) || !bytes.Contains(sink.Bytes(), []byte("limit_exceeded")) || sent == bytes.Contains(sink.Bytes(), []byte("local_export")) {
			t.Fatal(sink.String())
		}
	}
}

func TestReadHintOnlyForOrdinaryFailure(t *testing.T) {
	t.Parallel()
	for code, want := range map[string]int{"batch_unavailable": 1, "permission_denied": 0} {
		var out bytes.Buffer
		w := term.NewCommandOutput(&out)
		w.Failure("probe.v1", term.Issue{Code: code})
		w.SetReadHint("probe list")
		exit := term.ExitError
		w.Finish(&exit)
		var doc struct {
			Actions []struct{ Command, Effect string } `json:"next_actions"`
		}
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil || len(doc.Actions) != want || want == 1 && doc.Actions[0].Effect != "read" {
			t.Fatalf("%s: %v %s", code, err, &out)
		}
	}
}
