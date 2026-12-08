package main

import (
	"github.com/rychkin/Begom/internal/provisioning"
	"testing"
)

func TestRejectLocalAgentAddresses(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "::1", "0.0.0.0", "::", "bad/host", "host\nname", ""} {
		if _, err := address(provisioning.Credentials{Host: host, Port: 22}); err == nil {
			t.Errorf("accepted local or invalid target %q", host)
		}
	}
	for _, port := range []int{0, -1, 65536} {
		if _, err := address(provisioning.Credentials{Host: "192.0.2.1", Port: port}); err == nil {
			t.Errorf("accepted port %d", port)
		}
	}
}
