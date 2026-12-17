// Package jetkvm is a small JetKVM client: power state from /metrics, and
// everything else over the JSON-RPC data channel the web UI uses.
//
// A JetKVM keeps one login token and one WebRTC session. Opening a session
// here signs out any browser that is logged in to that JetKVM, so reads that
// can be served from /metrics never open one.
package jetkvm

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nr3v0/go-device-clients/tlspin"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/pion/webrtc/v4"
)

// ErrAuth marks a rejected password.
var ErrAuth = errors.New("login rejected; check the JetKVM password")

// ErrNoDC means the DC power extension is not the active extension.
var ErrNoDC = errors.New("the DC power extension is not active on this device")

type Client struct {
	base     string
	password string
	http     *http.Client
	// RPCTimeout bounds one JSON-RPC call.
	RPCTimeout time.Duration
}

func New(host, password string, verifyTLS bool) (*Client, error) {
	if host == "" {
		return nil, errors.New("host is required")
	}
	base := host
	if !strings.Contains(base, "://") {
		base = "http://" + base // JetKVM serves plain HTTP unless TLS was enabled on it
	}
	return &Client{
		base:       strings.TrimRight(base, "/"),
		password:   password,
		RPCTimeout: 30 * time.Second,
		http: &http.Client{
			Timeout: 15 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig:     &tls.Config{InsecureSkipVerify: !verifyTLS},
				MaxIdleConnsPerHost: 2, IdleConnTimeout: 60 * time.Second,
			},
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

// BaseURL is the device's address with its scheme and no trailing slash.
func (c *Client) BaseURL() string { return c.base }

// Metrics reads the unlabelled jetkvm_* gauges from /metrics.
func (c *Client) Metrics(ctx context.Context) (map[string]float64, error) {
	m, _, err := c.MetricsAndBuild(ctx)
	return m, err
}

// MetricsAndBuild reads the unlabelled jetkvm_* gauges and the labels of
// jetkvm_build_info (version, branch, revision) from /metrics.
func (c *Client) MetricsAndBuild(ctx context.Context) (map[string]float64, map[string]string, error) {
	get := func(auth bool) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/metrics", nil)
		if err != nil {
			return nil, err
		}
		if auth {
			req.SetBasicAuth("metrics", c.password)
		}
		return c.http.Do(req)
	}
	// Firmware up to 0.5.10 serves metrics openly; later firmware wants the
	// device password as HTTP Basic auth.
	resp, err := get(false)
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized && c.password != "" {
		resp.Body.Close()
		if resp, err = get(true); err != nil {
			return nil, nil, err
		}
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusTooManyRequests:
		return nil, nil, fmt.Errorf("metrics: %s: %w", resp.Status, ErrAuth)
	case resp.StatusCode != http.StatusOK:
		return nil, nil, fmt.Errorf("metrics: %s", resp.Status)
	}
	m, build := ParseMetricsAndBuild(io.LimitReader(resp.Body, 4<<20))
	return m, build, nil
}

// ParseMetrics keeps the unlabelled jetkvm_* gauges.
func ParseMetrics(r io.Reader) map[string]float64 {
	vals, _ := ParseMetricsAndBuild(r)
	return vals
}

// ParseMetricsAndBuild keeps the unlabelled jetkvm_* gauges and the labels
// of jetkvm_build_info.
func ParseMetricsAndBuild(r io.Reader) (map[string]float64, map[string]string) {
	vals, build := map[string]float64{}, map[string]string{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "jetkvm_") {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "jetkvm_build_info{"); ok {
			labels, _, _ := strings.Cut(rest, "}")
			for _, kv := range strings.Split(labels, ",") {
				if k, v, ok := strings.Cut(kv, "="); ok {
					build[k] = strings.Trim(v, `"`)
				}
			}
			continue
		}
		name, val, ok := strings.Cut(line, " ")
		if !ok || strings.Contains(name, "{") {
			continue
		}
		if f, err := strconv.ParseFloat(strings.TrimSpace(val), 64); err == nil {
			vals[name] = f
		}
	}
	return vals, build
}

// DCOn reports whether the DC module's output is on, read from /metrics.
func (c *Client) DCOn(ctx context.Context) (bool, error) {
	m, err := c.Metrics(ctx)
	if err != nil {
		return false, err
	}
	v, ok := m["jetkvm_dc_power_state"]
	if !ok {
		return false, ErrNoDC
	}
	return v >= 1, nil
}

// WaitDC polls /metrics until the DC output matches want.
func (c *Client) WaitDC(ctx context.Context, want bool, within time.Duration) error {
	deadline := time.Now().Add(within)
	var last error
	for {
		on, err := c.DCOn(ctx)
		if err == nil && on == want {
			return nil
		}
		last = err
		if time.Now().After(deadline) {
			if last != nil {
				return fmt.Errorf("could not confirm DC state: %w", last)
			}
			return fmt.Errorf("DC output did not report %s within %s", onOff(want), within)
		}
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func onOff(on bool) string {
	if on {
		return "On"
	}
	return "Off"
}

func (c *Client) login(ctx context.Context) (*http.Cookie, error) {
	body, _ := json.Marshal(map[string]string{"password": c.password})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/auth/login-local", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("login: %w", err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusTooManyRequests:
		return nil, fmt.Errorf("login: %s: %w", resp.Status, ErrAuth)
	case http.StatusBadRequest:
		return nil, nil // the device runs without a password
	default:
		return nil, fmt.Errorf("login: %s", resp.Status)
	}
	// Over HTTPS, firmware 0.5.12 names the cookie "__Secure-authToken"; over
	// HTTP, and on older firmware, it is "authToken". The cookie is sent back
	// under the name it was given, and only to this device (c.base).
	for _, ck := range resp.Cookies() {
		if ck.Name == "authToken" || ck.Name == "__Secure-authToken" {
			return ck, nil
		}
	}
	return nil, errors.New("login returned no session cookie")
}

func (c *Client) logout(ck *http.Cookie) {
	if ck == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/auth/logout", nil)
	if err != nil {
		return
	}
	req.AddCookie(ck)
	if resp, err := c.http.Do(req); err == nil {
		resp.Body.Close()
	}
}

// RPC sends one JSON-RPC call over an open session and returns its result.
type RPC func(method string, params map[string]any) (json.RawMessage, error)

type signal struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

// Session logs in, opens the device's JSON-RPC data channel, runs fn, and
// tears everything down again.
func (c *Client) Session(ctx context.Context, fn func(call RPC) error) error {
	cookie, err := c.login(ctx)
	if err != nil {
		return err
	}
	defer c.logout(cookie)

	hdr := http.Header{}
	if cookie != nil {
		hdr.Set("Cookie", cookie.Name+"="+cookie.Value)
	}
	ws, _, err := websocket.Dial(ctx, c.base+"/webrtc/signaling/client", &websocket.DialOptions{HTTPClient: c.http, HTTPHeader: hdr})
	if err != nil {
		return fmt.Errorf("signalling: %w", err)
	}
	defer ws.CloseNow()
	ws.SetReadLimit(1 << 20)

	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return fmt.Errorf("webrtc: %w", err)
	}
	defer pc.Close()
	dc, err := pc.CreateDataChannel("rpc", nil)
	if err != nil {
		return fmt.Errorf("webrtc: %w", err)
	}
	opened := make(chan struct{})
	replies := make(chan []byte, 64)
	dc.OnOpen(func() { close(opened) })
	dc.OnMessage(func(m webrtc.DataChannelMessage) {
		select {
		case replies <- m.Data:
		default:
		}
	})

	offer, err := pc.CreateOffer(nil)
	if err != nil {
		return fmt.Errorf("webrtc: %w", err)
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(offer); err != nil {
		return fmt.Errorf("webrtc: %w", err)
	}
	select {
	case <-gathered:
	case <-ctx.Done():
		return ctx.Err()
	}
	sd, _ := json.Marshal(pc.LocalDescription())
	msg, _ := json.Marshal(map[string]any{"type": "offer", "data": map[string]string{"sd": base64.StdEncoding.EncodeToString(sd)}})
	if err := ws.Write(ctx, websocket.MessageText, msg); err != nil {
		return fmt.Errorf("signalling: %w", err)
	}

	// Feed the device's answer and ICE candidates to the peer connection.
	sigErr := make(chan error, 1)
	sctx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		answered := false
		var pending []webrtc.ICECandidateInit
		for {
			_, data, err := ws.Read(sctx)
			if err != nil {
				if !answered {
					sigErr <- fmt.Errorf("signalling: %w", err)
				}
				return
			}
			var s signal
			if json.Unmarshal(data, &s) != nil {
				continue
			}
			switch s.Type {
			case "answer":
				var b64 string
				var desc webrtc.SessionDescription
				if json.Unmarshal(s.Data, &b64) != nil {
					sigErr <- errors.New("signalling: unreadable answer")
					return
				}
				raw, err := base64.StdEncoding.DecodeString(b64)
				if err != nil || json.Unmarshal(raw, &desc) != nil {
					sigErr <- errors.New("signalling: unreadable answer")
					return
				}
				if err := pc.SetRemoteDescription(desc); err != nil {
					sigErr <- fmt.Errorf("webrtc: %w", err)
					return
				}
				answered = true
				for _, cand := range pending {
					pc.AddICECandidate(cand)
				}
			case "new-ice-candidate":
				var cand webrtc.ICECandidateInit
				if json.Unmarshal(s.Data, &cand) != nil || cand.Candidate == "" {
					continue
				}
				if answered {
					pc.AddICECandidate(cand)
				} else {
					pending = append(pending, cand)
				}
			}
		}
	}()

	select {
	case <-opened:
	case err := <-sigErr:
		return err
	case <-ctx.Done():
		return fmt.Errorf("control channel did not open: %w", ctx.Err())
	}

	id := 0
	call := func(method string, params map[string]any) (json.RawMessage, error) {
		id++
		if params == nil {
			params = map[string]any{}
		}
		req, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params, "id": id})
		if err := dc.SendText(string(req)); err != nil {
			return nil, fmt.Errorf("%s: %w", method, err)
		}
		timeout := time.NewTimer(c.RPCTimeout)
		defer timeout.Stop()
		for {
			select {
			case data := <-replies:
				var resp struct {
					ID     *int            `json:"id"`
					Result json.RawMessage `json:"result"`
					Error  json.RawMessage `json:"error"`
				}
				// Events and replies to other calls carry no matching id.
				if json.Unmarshal(data, &resp) != nil || resp.ID == nil || *resp.ID != id {
					continue
				}
				if len(resp.Error) > 0 && string(resp.Error) != "null" {
					return nil, fmt.Errorf("%s: %s", method, resp.Error)
				}
				return resp.Result, nil
			case <-timeout.C:
				return nil, fmt.Errorf("%s: no reply from the device", method)
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	return fn(call)
}
