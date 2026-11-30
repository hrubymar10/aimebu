package main

import (
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func TestMain(m *testing.M) { testenv.Main(m) }

func TestDeriveDockerHost(t *testing.T) {
	for _, tc := range []struct {
		name, explicit, route, want string
		container                   bool
		bad                         bool
	}{
		{name: "host", want: "host-gateway"},
		{name: "container route", container: true, route: "172.18.0.4", want: "172.18.0.4"},
		{name: "explicit overrides route", explicit: "10.1.2.3", container: true, route: "172.18.0.4", want: "10.1.2.3"},
		{name: "missing route", container: true, bad: true},
		{name: "loopback route", container: true, route: "127.0.0.1", bad: true},
		{name: "invalid explicit", explicit: "host-gateway", bad: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := deriveDockerHost(tc.explicit, tc.container, tc.route)
			if tc.bad {
				if err == nil || !strings.Contains(err.Error(), "IPv4 address") {
					t.Fatalf("got %q, err %v", got, err)
				}
			} else if err != nil || got != tc.want {
				t.Fatalf("got %q, err %v; want %q", got, err, tc.want)
			}
		})
	}
}
