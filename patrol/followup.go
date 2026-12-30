package patrol

import (
	"fmt"
	"strings"

	"github.com/gatework/netops/v2/term"
)

func (p Page) sourceReport(module string) (Report, bool) {
	for _, r := range p.Reports {
		if r.Module == module {
			return r, true
		}
	}
	return Report{}, false
}

// Only a domain-provided, pinned observation can offer a findings query.
// No presentation text or arbitrary argument map is forwarded.
func (p Page) inspection(i Item) (string, bool) {
	if i.PatrolRef == "" || i.DeviceKey == "" || i.Rule == "" || i.Next != i.Module+".findings" {
		return "", false
	}
	r, ok := p.sourceReport(i.Module)
	if !ok || r.After == "" {
		return "", false
	}
	return r.After, true
}

func (p Page) nextActions(includeEnv bool) []object {
	out := []object{}
	for _, i := range p.Items {
		batch, ok := p.inspection(i)
		if !ok {
			continue
		}
		args := object{"collection_id": batch, "device_key": i.DeviceKey, "rule": i.Rule, "patrol_ref": i.PatrolRef}
		if includeEnv {
			args["environment"] = p.Environment
		}
		out = append(out, object{"operation": i.Next, "arguments": args})
		if len(out) == 3 {
			break
		}
	}
	return out
}

func (p Page) renderInspection(b *strings.Builder, i Item, position int) {
	batch, ok := p.inspection(i)
	if !ok {
		return
	}
	cmd := []string{"netops", "evidence", i.Next, "--environment", p.Environment,
		"--collection-id", batch, "--device-key", i.DeviceKey,
		"--rule", i.Rule, "--patrol-ref", i.PatrolRef}
	fmt.Fprintf(b, "核对原对象 [%d]  %s\n", position, term.ShellCommand(cmd))
}
