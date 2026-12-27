package operator_test

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gatework/netops/v2/operator"
)

func TestNativeArguments(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                        string
		args, flags, operands, want []string
	}{
		{"flags", []string{"report", "--json"}, []string{"--format=text"}, nil, []string{"report", "--json", "--format=text"}},
		{"operands", []string{"check"}, nil, []string{"--live"}, []string{"check", "--", "--live"}},
		{"existing", []string{"device", "--", "sw1"}, []string{"--environment=lab"}, []string{"sw2", "--json"}, []string{"device", "--environment=lab", "--", "sw1", "sw2", "--json"}},
		{"literal", []string{"find", "--", "--"}, []string{"--all"}, nil, []string{"find", "--all", "--", "--"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			args := slices.Grow(slices.Clone(tc.args), 8)
			got := operator.NativeArguments(args, tc.flags, tc.operands)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("argv %q, want %q", got, tc.want)
			}
			got[0] = "edited"
			if !slices.Equal(args, tc.args) {
				t.Fatal("modified caller's command")
			}
		})
	}
}

func TestArtifactReceiptProjectsDecodedPaths(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("tmp", "a&b")
	in := filepath.Join(dir, "in", "report.json")
	out := filepath.Join(dir, "out", "scripts")
	data, err := json.Marshal([]any{map[string]any{in: out}, json.Number("9007199254740993")})
	if err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage(strings.ReplaceAll(string(data), "/", `\/`))
	doc := map[string]any{"result": raw, "message": "read " + in}
	got, err := operator.ArtifactReceipt(doc, dir, "archive")
	want := map[string]any{
		"result":  []any{map[string]any{"report.json": filepath.Join("archive", "scripts")}, json.Number("9007199254740993")},
		"message": "read report.json",
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("projected %#v, %v", got, err)
	}
	if !reflect.DeepEqual(doc["result"], raw) || doc["message"] != "read "+in {
		t.Fatal("modified native receipt")
	}
	doc = map[string]any{in: 1, "report.json": 2}
	if _, err := operator.ArtifactReceipt(doc, dir, ""); !errors.Is(err, operator.ErrResult) {
		t.Fatalf("colliding references: %v", err)
	}
}
