package web

import (
	"net"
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
