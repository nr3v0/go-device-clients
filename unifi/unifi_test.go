package unifi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Trimmed from a real USP-PDU-Pro record: USB outlets are unmetered, AC
// outlets report power as strings.
const deviceJSON = `{"meta":{"rc":"ok"},"data":[
 {"_id":"sw1","name":"Switch","mac":"aa:aa:aa:aa:aa:aa","model":"US48"},
 {"_id":"pdu1","name":"USP PDU Pro - Mini","mac":"02:00:5e:00:53:47","ip":"192.0.2.151","model":"USPPDUP","state":1,
  "outlet_ac_power_consumption":"340.674",
  "outlet_overrides":[{"name":"USB Outlet 1","index":1,"relay_state":true,"cycle_enabled":false},
                      {"name":"node-1","index":8,"relay_state":true,"cycle_enabled":false}],
  "outlet_table":[{"index":1,"relay_state":true,"name":"USB Outlet 1","outlet_caps":1},
                  {"index":8,"relay_state":true,"name":"node-1","outlet_caps":3,"outlet_power":"43.279"},
                  {"index":9,"relay_state":false,"name":"spare","outlet_caps":3,"outlet_power":"0.000"}]}
]}`

type controller struct {
	t      *testing.T
	gotKey string
	put    map[string]any
	putTo  string
}

func (c *controller) server() *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /proxy/network/api/s/default/stat/device", func(w http.ResponseWriter, r *http.Request) {
		c.gotKey = r.Header.Get("X-API-KEY")
		if c.gotKey != "key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		io.WriteString(w, deviceJSON)
	})
	mux.HandleFunc("PUT /proxy/network/api/s/default/rest/device/{id}", func(w http.ResponseWriter, r *http.Request) {
		c.putTo = r.PathValue("id")
		json.NewDecoder(r.Body).Decode(&c.put)
		io.WriteString(w, `{"meta":{"rc":"ok"},"data":[]}`)
	})
	ts := httptest.NewTLSServer(mux)
	c.t.Cleanup(ts.Close)
	return ts
}

func TestPDUs(t *testing.T) {
	c := &controller{t: t}
	cl, _ := New(c.server().URL, "key", "", false)
	pdus, err := cl.PDUs(context.Background())
	if err != nil || len(pdus) != 1 {
		t.Fatalf("pdus = %+v, %v (non-PDU devices must be filtered out)", pdus, err)
	}
	p := pdus[0]
	if p.Name != "USP PDU Pro - Mini" || !p.Online || p.TotalWatts != 340.674 || len(p.Outlets) != 3 {
		t.Fatalf("pdu = %+v", p)
	}
	if o, _ := p.Outlet(1); o.Metered {
		t.Error("USB outlet should be unmetered")
	}
	if o, ok := p.Outlet(8); !ok || !o.Metered || o.Watts != 43.279 || !o.Relay {
		t.Errorf("outlet 8 = %+v", o)
	}
	for _, ref := range []string{"USPPDUPro-Mini", "usp pdu pro - mini", "02:00:5E:00:53:47", "02005e005347", "192.0.2.151"} {
		if !p.Matches(ref) {
			t.Errorf("%q should match", ref)
		}
	}
	for _, ref := range []string{"", "USPPDUPro", "192.0.2.15"} {
		if p.Matches(ref) {
			t.Errorf("%q should not match", ref)
		}
	}
}

func TestSetRelayChangesOnlyTheTargetOutlet(t *testing.T) {
	c := &controller{t: t}
	cl, _ := New(c.server().URL, "key", "", false)
	if err := cl.SetRelay(context.Background(), "pdu1", 8, false); err != nil {
		t.Fatal(err)
	}
	if c.putTo != "pdu1" {
		t.Fatalf("PUT went to %q", c.putTo)
	}
	ov := c.put["outlet_overrides"].([]any)
	if len(ov) != 2 {
		t.Fatalf("overrides = %v", ov)
	}
	usb, target := ov[0].(map[string]any), ov[1].(map[string]any)
	if usb["relay_state"] != true || usb["name"] != "USB Outlet 1" {
		t.Errorf("another outlet was altered: %v", usb)
	}
	if target["relay_state"] != false || target["name"] != "node-1" || target["index"] != float64(8) {
		t.Errorf("target outlet = %v", target)
	}

	// An outlet with no existing override gets one, keeping its name.
	if err := cl.SetRelay(context.Background(), "pdu1", 9, true); err != nil {
		t.Fatal(err)
	}
	ov = c.put["outlet_overrides"].([]any)
	last := ov[len(ov)-1].(map[string]any)
	if len(ov) != 3 || last["name"] != "spare" || last["relay_state"] != true {
		t.Errorf("new override = %v", ov)
	}

	if err := cl.SetRelay(context.Background(), "pdu1", 99, false); err == nil {
		t.Error("nonexistent outlet should be refused")
	}
	if err := cl.SetRelay(context.Background(), "nope", 8, false); err == nil {
		t.Error("unknown PDU should be refused")
	}
}

func TestBadKey(t *testing.T) {
	c := &controller{t: t}
	cl, _ := New(c.server().URL, "wrong", "", false)
	if _, err := cl.PDUs(context.Background()); err == nil {
		t.Fatal("rejected API key should be an error")
	}
}
