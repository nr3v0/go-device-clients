// Package unifi reads UniFi PDU outlet state and power draw from a UniFi
// Network controller and switches outlet relays.
package unifi

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nr3v0/go-device-clients/tlspin"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Outlet struct {
	Index   int
	Name    string
	Relay   bool // true = outlet is powered
	Metered bool
	Watts   float64
}

type PDU struct {
	ID         string
	Name       string
	MAC        string
	IP         string
	Model      string
	Online     bool
	TotalWatts float64
	Outlets    []Outlet
}

// Matches reports whether ref names this PDU. A reference may be the
// controller's device name (compared ignoring case, spaces and punctuation,
// so "USPPDUPro-Mini" matches "USP PDU Pro - Mini"), its MAC, or its IP.
func (p PDU) Matches(ref string) bool {
	n := normalize(ref)
	return n != "" && (n == normalize(p.Name) || n == normalize(p.MAC) || ref == p.IP)
}

func (p PDU) Outlet(index int) (Outlet, bool) {
	for _, o := range p.Outlets {
		if o.Index == index {
			return o, true
		}
	}
	return Outlet{}, false
}

func normalize(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

type Client struct {
	base, key, site string
	http            *http.Client

	mu      sync.Mutex
	devs    []rawDevice // last /stat/device read, reused briefly by PoEPorts
	devsAt  time.Time
	known   []rawClient // every client the controller remembers
	knownAt time.Time
}

func New(url, apiKey, site string, verifyTLS bool) (*Client, error) {
	if url == "" || apiKey == "" {
		return nil, errors.New("unifi: url and api_key are required")
	}
	if site == "" {
		site = "default"
	}
	return &Client{
		base: strings.TrimRight(url, "/"), key: apiKey, site: site,
		http: &http.Client{
			Timeout:   20 * time.Second,
			Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: !verifyTLS}},
		},
	}, nil
}

// PinTLS switches the client to trust on first use: the key the server presents is recorded
// in dir at the first connection and required from then on (see package tlspin). It replaces
// the verifyTLS choice made in New. It does nothing for an address that is not https.
func (c *Client) PinTLS(dir string) {
	hp := tlspin.HostPort(c.base)
	if hp == "" {
		return
	}
	if t, ok := c.http.Transport.(*http.Transport); ok {
		t.TLSClientConfig = tlspin.Config(dir, hp)
	}
}

// num accepts the controller's habit of sending numbers as strings.
type num float64

func (n *num) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil // an unparsable reading is treated as absent, not fatal
	}
	*n = num(f)
	return nil
}

type rawDevice struct {
	ID          string `json:"_id"`
	Name        string `json:"name"`
	MAC         string `json:"mac"`
	IP          string `json:"ip"`
	Model       string `json:"model"`
	State       int    `json:"state"`
	TotalWatts  num    `json:"outlet_ac_power_consumption"`
	OutletTable []struct {
		Index int    `json:"index"`
		Name  string `json:"name"`
		Relay bool   `json:"relay_state"`
		Power *num   `json:"outlet_power"`
	} `json:"outlet_table"`
	OutletOverrides []map[string]any `json:"outlet_overrides"`
	PortTable       []struct {
		Index   int    `json:"port_idx"`
		Name    string `json:"name"`
		Capable bool   `json:"port_poe"`
		Enabled bool   `json:"poe_enable"` // true while the port is delivering power
		Power   num    `json:"poe_power"`
	} `json:"port_table"`
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/proxy/network/api/s/"+c.site+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("X-API-KEY", c.key)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("unifi: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("unifi: API key rejected (%d)", resp.StatusCode)
	}
	var env struct {
		Meta struct {
			RC  string `json:"rc"`
			Msg string `json:"msg"`
		} `json:"meta"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return fmt.Errorf("unifi: %s %s: %s", method, path, resp.Status)
	}
	if resp.StatusCode > 299 || (env.Meta.RC != "" && env.Meta.RC != "ok") {
		msg := env.Meta.Msg
		if msg == "" {
			msg = resp.Status
		}
		return fmt.Errorf("unifi: %s %s: %s", method, path, msg)
	}
	if out != nil {
		return json.Unmarshal(env.Data, out)
	}
	return nil
}

// devices reads every adopted device. A read no older than maxAge is reused.
func (c *Client) devices(ctx context.Context, maxAge time.Duration) ([]rawDevice, error) {
	c.mu.Lock()
	if maxAge > 0 && c.devs != nil && time.Since(c.devsAt) < maxAge {
		devs := c.devs
		c.mu.Unlock()
		return devs, nil
	}
	c.mu.Unlock()
	var devs []rawDevice
	if err := c.do(ctx, http.MethodGet, "/stat/device", nil, &devs); err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.devs, c.devsAt = devs, time.Now()
	c.mu.Unlock()
	return devs, nil
}

func (c *Client) rawPDUs(ctx context.Context) ([]rawDevice, error) {
	devs, err := c.devices(ctx, 0)
	if err != nil {
		return nil, err
	}
	var out []rawDevice
	for _, d := range devs {
		if len(d.OutletTable) > 0 {
			out = append(out, d)
		}
	}
	return out, nil
}

// PDUs returns every adopted device that has switchable outlets.
func (c *Client) PDUs(ctx context.Context) ([]PDU, error) {
	raw, err := c.rawPDUs(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]PDU, 0, len(raw))
	for _, d := range raw {
		p := PDU{ID: d.ID, Name: d.Name, MAC: d.MAC, IP: d.IP, Model: d.Model, Online: d.State == 1, TotalWatts: float64(d.TotalWatts)}
		for _, o := range d.OutletTable {
			ol := Outlet{Index: o.Index, Name: o.Name, Relay: o.Relay}
			if o.Power != nil {
				ol.Metered, ol.Watts = true, float64(*o.Power)
			}
			p.Outlets = append(p.Outlets, ol)
		}
		out = append(out, p)
	}
	return out, nil
}

// SetRelay powers one outlet on or off. The controller stores outlet
// settings as one list per device, so the current list is re-read and only
// the target outlet's relay_state is changed; names and the other outlets
// are sent back untouched.
func (c *Client) SetRelay(ctx context.Context, pduID string, outlet int, on bool) error {
	raw, err := c.rawPDUs(ctx)
	if err != nil {
		return err
	}
	for _, d := range raw {
		if d.ID != pduID {
			continue
		}
		var name string
		found := false
		for _, o := range d.OutletTable {
			if o.Index == outlet {
				name, found = o.Name, true
			}
		}
		if !found {
			return fmt.Errorf("unifi: %s has no outlet %d", d.Name, outlet)
		}
		overrides := d.OutletOverrides
		patched := false
		for _, ov := range overrides {
			if idx, ok := ov["index"].(float64); ok && int(idx) == outlet {
				ov["relay_state"] = on
				patched = true
			}
		}
		if !patched {
			overrides = append(overrides, map[string]any{"index": outlet, "name": name, "relay_state": on, "cycle_enabled": false})
		}
		return c.do(ctx, http.MethodPut, "/rest/device/"+d.ID, map[string]any{"outlet_overrides": overrides}, nil)
	}
	return fmt.Errorf("unifi: PDU %s not found on the controller", pduID)
}
