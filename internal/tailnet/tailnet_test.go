package tailnet

import (
	"context"
	"testing"
)

func TestDisabledNode(t *testing.T) {
	n, err := Start(context.Background(), Config{Enabled: false}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n.Server() != nil {
		t.Fatal("disabled node should not create a tsnet server")
	}
	if _, err := n.DialContext(context.Background(), "tcp", "example.com:443"); err == nil {
		t.Fatal("disabled node DialContext should fail")
	}
	if err := n.Close(); err != nil {
		t.Fatal(err)
	}
}
