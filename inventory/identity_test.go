package inventory

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/gatework/netops/v2/secret"
)

func TestCachePrincipalMatchesAuthentication(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for _, key := range []string{"", "key-one", "key-two"} {
		h, err := newHTTP(httpOptions{URL: "https://example.invalid", Username: "alice", APIKey: secret.New(key)})
		if err != nil {
			t.Fatal(err)
		}
		if seen[h.Identity()] {
			t.Fatal("unrelated principals share inventory cache")
		}
		seen[h.Identity()] = true
	}
	cause := errors.New("sensitive")
	err := sourceError("fetch", cause)
	if strings.Contains(fmt.Sprintf("%v %#v", err, err), cause.Error()) || !errors.Is(err, cause) || !errors.Is(err, ErrSource) {
		t.Fatal("unsafe source failure")
	}
}

func TestBorrowedClientDoesNotForwardCredentials(t *testing.T) {
	t.Parallel()
	client := &http.Client{Transport: http.DefaultTransport}
	h, err := newHTTP(httpOptions{URL: "https://example.invalid", Client: client})
	if err != nil {
		t.Fatal(err)
	}
	borrowed, ok := h.o.Client.(*http.Client)
	if !ok || borrowed == client || borrowed.Transport != client.Transport || client.CheckRedirect != nil ||
		borrowed.CheckRedirect == nil || !errors.Is(borrowed.CheckRedirect(nil, nil), http.ErrUseLastResponse) {
		t.Fatal("client was mutated or allowed a redirect")
	}
}
