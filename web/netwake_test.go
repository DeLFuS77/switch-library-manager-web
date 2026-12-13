package web

import (
	"net"
	"net/http/httptest"
	"testing"
)

// The card of an address of this computer gives its MAC address; an address no card has, none.
func TestMacOfAddress(t *testing.T) {
	if mac := macOfAddress(net.ParseIP("203.0.113.77")); mac != "" {
		t.Errorf("an address of no card gave %q", mac)
	}
	interfaces, _ := net.Interfaces()
	for _, card := range interfaces {
		if len(card.HardwareAddr) != 6 {
			continue
		}
		addresses, _ := card.Addrs()
		for _, address := range addresses {
			if network, ok := address.(*net.IPNet); ok && !network.IP.IsLoopback() {
				if mac := macOfAddress(network.IP); mac != card.HardwareAddr.String() {
					t.Errorf("%s gave %q, its card is %s", network.IP, mac, card.HardwareAddr)
				}
				return
			}
		}
	}
	t.Skip("no network card with an address")
}

// The MAC address written by hand (SLM_WAKE_MAC): as NXDock reads it, or nothing when it is not one.
func TestWakeMacSet(t *testing.T) {
	for value, want := range map[string]string{
		"A4:BB:6D:01:2F:EE":       "a4:bb:6d:01:2f:ee",
		" a4-bb-6d-01-2f-ee ":     "a4:bb:6d:01:2f:ee",
		"":                        "",
		"nonsense":                "",
		"00:00:00:00:00:00":       "",
		"a4:bb:6d:01:2f:ee:01:02": "",
	} {
		got, ok := wakeMacSet(value)
		if got != want || ok != (want != "") {
			t.Errorf("%q gave %q, %v; want %q", value, got, ok, want)
		}
	}
}

// Set by hand, it is told also where no card would be found (in a container, over loopback).
func TestNetWakeAddressByHand(t *testing.T) {
	t.Setenv(WAKE_MAC_ENV, "A4:BB:6D:01:2F:EE")
	r := httptest.NewRequest("GET", "/install/catalog", nil)
	if got := netWakeAddress(r); got != "a4:bb:6d:01:2f:ee" {
		t.Errorf("got %q", got)
	}
}
