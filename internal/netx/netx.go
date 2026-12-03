// Package netx holds process-wide network settings.
package netx

import (
	"context"
	"net"
	"net/http"
	"time"

	"github.com/gorilla/websocket"
)

// ForceIPv4 makes every default HTTP client (ours, gokiteconnect's, Telegram)
// and the Kite ticker's websocket dialer connect over IPv4 only.
//
// Why: from AWS (ap-south-1) Kite's IPv6 edge answers 502/503 while IPv4
// works, and Go prefers IPv6 when both resolve. Kite and Telegram are fully
// reachable over IPv4, so this costs nothing elsewhere.
func ForceIPv4() {
	d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if network == "tcp" {
			network = "tcp4"
		}
		return d.DialContext(ctx, network, addr)
	}
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		t.DialContext = dial
	}
	websocket.DefaultDialer.NetDialContext = dial
}
