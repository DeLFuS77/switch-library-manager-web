package web

import (
	"net"
	"net/http"
	"os"
	"strings"
)

// WAKE_MAC_ENV is the MAC address to tell NXDock by hand, for the app in a container on a computer
// that sleeps (Docker Desktop): the container cannot see the card of the computer.
const WAKE_MAC_ENV = "SLM_WAKE_MAC"

// netWakeAddress is the MAC address of the network card a request came in on, as NXDock needs it
// to wake the computer of the app with Wake-on-LAN: the card that has the address the console
// reached. Empty in a container (Docker gives it a card of its own, not the one of the computer;
// a server in a container rarely sleeps anyway) and when no card has that address. SLM_WAKE_MAC,
// when set to a MAC address, is told instead, also in a container.
func netWakeAddress(r *http.Request) string {
	if mac, ok := wakeMacSet(os.Getenv(WAKE_MAC_ENV)); ok {
		return mac
	}
	if runningInContainer() {
		return ""
	}
	local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok {
		return ""
	}
	tcp, ok := local.(*net.TCPAddr)
	if !ok || tcp.IP.IsLoopback() {
		return ""
	}
	return macOfAddress(tcp.IP)
}

// wakeMacSet is the MAC address written by hand, as NXDock reads it (aa:bb:cc:dd:ee:ff, small
// letters); false when it is empty or not one (dashes and capitals are taken).
func wakeMacSet(value string) (string, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", false
	}
	mac, err := net.ParseMAC(value)
	if err != nil || len(mac) != 6 {
		return "", false
	}
	zero := true
	for _, b := range mac {
		zero = zero && b == 0
	}
	if zero {
		return "", false
	}
	return mac.String(), true
}

// macOfAddress is the MAC address of the card that has the address, or "".
func macOfAddress(ip net.IP) string {
	interfaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, card := range interfaces {
		if len(card.HardwareAddr) != 6 {
			continue
		}
		addresses, err := card.Addrs()
		if err != nil {
			continue
		}
		for _, address := range addresses {
			if network, ok := address.(*net.IPNet); ok && network.IP.Equal(ip) {
				return card.HardwareAddr.String()
			}
		}
	}
	return ""
}
