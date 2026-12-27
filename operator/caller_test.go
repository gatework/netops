package operator_test

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/gatework/netops/v2/operator"
)

func TestCallerScopeAndIsolation(t *testing.T) {
	t.Parallel()
	root := bytes.Repeat([]byte{0x20}, 32)
	c := operator.Caller{Actor: "alice", Environment: "lab", TokenID: "token", Managed: true, PolicyDigest: "policy", Fields: map[string]bool{"mac": true}}
	first, err := operator.ScopeCaller(c, root)
	if err != nil {
		t.Fatal(err)
	}
	expected := bytes.Clone(first.Key)
	ctx := operator.WithCaller(t.Context(), first)
	first.Key[0] ^= 1
	first.Fields["mac"] = false
	got, ok := operator.CallerFrom(ctx)
	if !ok || !got.Fields["mac"] || !bytes.Equal(got.Key, expected) {
		t.Fatal("caller input shared with callback")
	}
	clear(got.Key)
	clear(got.Fields)
	again, _ := operator.CallerFrom(ctx)
	if !again.Fields["mac"] || !bytes.Equal(again.Key, expected) {
		t.Fatal("shared projection leaked state")
	}
	for name, modify := range map[string]func(*operator.Caller){
		"actor":       func(c *operator.Caller) { c.Actor = "bob" },
		"token":       func(c *operator.Caller) { c.TokenID = "another" },
		"policy":      func(c *operator.Caller) { c.PolicyDigest = "updated" },
		"environment": func(c *operator.Caller) { c.Environment = "prod" },
		"transport":   func(c *operator.Caller) { c.Managed = false },
		"fields":      func(c *operator.Caller) { c.Fields = nil },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			other, _ := operator.CallerFrom(ctx)
			modify(&other)
			more, err := operator.ScopeCaller(other, root)
			if err != nil || bytes.Equal(more.Key, expected) {
				t.Fatal("identity scope collision", err)
			}
		})
	}
	raw, err := json.Marshal(again)
	if err != nil || bytes.Contains(raw, []byte("Key")) {
		t.Fatal("serialized secret")
	}
}

func TestPrivateIdentityKeys(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "identity")
	key := bytes.Repeat([]byte{0x20}, 32)
	for _, body := range [][]byte{key, []byte(hex.EncodeToString(key) + "\n")} {
		if err := os.WriteFile(path, body, 0600); err != nil {
			t.Fatal(err)
		}
		got, err := operator.LoadIdentityKey(path)
		if err != nil || !bytes.Equal(got, key) {
			t.Fatal(err)
		}
	}
	link := path + ".link"
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{link, path, "relative"} {
		if _, err := operator.LoadIdentityKey(invalid); err == nil {
			t.Fatal("unsafe key accepted")
		}
	}
}

func TestExplicitSaveGrant(t *testing.T) {
	t.Parallel()
	for grants, want := range map[string]bool{"": false, "plan": false, "save": false, "plan,save": true} {
		g, err := operator.ParseGrants(grants)
		if err != nil {
			t.Fatal(err)
		}
		got, err := g.Permits("plan+save")
		if err != nil || got != want {
			t.Fatalf("grants %q: %t %v", grants, got, err)
		}
	}
}
