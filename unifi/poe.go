package unifi

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// PoEClient is a wired network client together with the switch port it is
// plugged into.
type PoEClient struct {
	IP, MAC, Name string
	Online        bool // currently connected, as opposed to remembered
	SwitchMAC     string
	SwitchName    string
	Port          int
	PortName      string
	Capable       bool    // the port can supply PoE
	Delivering    bool    // the port is supplying power right now
	Watts         float64 // PoE draw
	Others        int     // other connected clients seen behind the same port
}

// Matches reports whether host (an IP address or a name) is this client.
func (p PoEClient) Matches(host string) bool {
	return host != "" && (host == p.IP || strings.EqualFold(host, p.Name))
}

type rawClient struct {
	MAC      string `json:"mac"`
	IP       string `json:"ip"`
	LastIP   string `json:"last_ip"`
	Name     string `json:"name"`
	Hostname string `json:"hostname"`
	Wired    bool   `json:"is_wired"`
	SwMAC    string `json:"sw_mac"`
	SwPort   int    `json:"sw_port"`
	LastMAC  string `json:"last_uplink_mac"`
	LastPort int    `json:"last_uplink_remote_port"`
	LastSeen int64  `json:"last_seen"`
}

const knownClientsTTL = 10 * time.Minute

// knownClients lists every client the controller remembers, connected or
// not. It changes rarely and is large, so it is cached.
func (c *Client) knownClients(ctx context.Context) ([]rawClient, error) {
	c.mu.Lock()
	if c.known != nil && time.Since(c.knownAt) < knownClientsTTL {
		k := c.known
		c.mu.Unlock()
		return k, nil
	}
	c.mu.Unlock()
	var k []rawClient
	if err := c.do(ctx, http.MethodGet, "/rest/user", nil, &k); err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.known, c.knownAt = k, time.Now()
	c.mu.Unlock()
	return k, nil
}

// PoEPorts returns every wired client with a known switch port. Connected
// clients come first-hand from the switch; a client that has dropped off the
// network (for example a hung KVM) is placed on the port it was last seen on.
func (c *Client) PoEPorts(ctx context.Context) ([]PoEClient, error) {
	devs, err := c.devices(ctx, 5*time.Second)
	if err != nil {
		return nil, err
	}
	var live []rawClient
	if err := c.do(ctx, http.MethodGet, "/stat/sta", nil, &live); err != nil {
		return nil, err
	}
	known, err := c.knownClients(ctx)
	if err != nil {
		known = nil // connected clients are still usable
	}

	type portKey struct {
		mac  string
		port int
	}
	perPort := map[portKey]int{}
	for _, cl := range live {
		if cl.Wired && cl.SwMAC != "" {
			perPort[portKey{cl.SwMAC, cl.SwPort}]++
		}
	}
	build := func(cl rawClient, ip, swMAC string, port int, online bool) (PoEClient, bool) {
		if !cl.Wired || swMAC == "" || port == 0 || ip == "" {
			return PoEClient{}, false
		}
		out := PoEClient{IP: ip, MAC: cl.MAC, Name: cl.Name, Online: online, SwitchMAC: swMAC, Port: port}
		if out.Name == "" {
			out.Name = cl.Hostname
		}
		out.Others = perPort[portKey{swMAC, port}]
		if online {
			out.Others--
		}
		for _, d := range devs {
			if d.MAC != swMAC {
				continue
			}
			out.SwitchName = d.Name
			for _, pt := range d.PortTable {
				if pt.Index == port {
					out.PortName, out.Capable = pt.Name, pt.Capable
					out.Delivering = pt.Capable && pt.Enabled && pt.Power > 0
					out.Watts = float64(pt.Power)
					return out, true
				}
			}
		}
		return PoEClient{}, false // uplink is not a switch we can see
	}

	var out []PoEClient
	seen := map[string]bool{}
	for _, cl := range live {
		if pc, ok := build(cl, cl.IP, cl.SwMAC, cl.SwPort, true); ok {
			out = append(out, pc)
			seen[cl.MAC] = true
		}
	}
	// Remembered clients, most recently seen first so a reused address
	// resolves to its latest owner.
	newest := map[string]rawClient{}
	for _, cl := range known {
		if seen[cl.MAC] || cl.LastIP == "" {
			continue
		}
		if cur, ok := newest[cl.LastIP]; !ok || cl.LastSeen > cur.LastSeen {
			newest[cl.LastIP] = cl
		}
	}
	liveIP := map[string]bool{}
	for _, pc := range out {
		liveIP[pc.IP] = true
	}
	for ip, cl := range newest {
		if liveIP[ip] {
			continue
		}
		if pc, ok := build(cl, ip, cl.LastMAC, cl.LastPort, false); ok {
			out = append(out, pc)
		}
	}
	return out, nil
}

// CyclePoE asks a switch to drop and restore PoE on one port. This is the
// controller's own "power cycle" command; it does not touch the port's
// stored configuration.
func (c *Client) CyclePoE(ctx context.Context, switchMAC string, port int) error {
	if switchMAC == "" || port <= 0 {
		return fmt.Errorf("unifi: no switch port to cycle")
	}
	return c.do(ctx, http.MethodPost, "/cmd/devmgr", map[string]any{"cmd": "power-cycle", "mac": switchMAC, "port_idx": port}, nil)
}
