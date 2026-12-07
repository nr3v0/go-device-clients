package unifi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

const poeDevices = `{"meta":{"rc":"ok"},"data":[
 {"_id":"sw1","name":"Switch","mac":"aa:aa","port_table":[
   {"port_idx":5,"name":"jet","port_poe":true,"poe_enable":false,"poe_power":"0.00"},
   {"port_idx":13,"name":"nano5","port_poe":true,"poe_enable":true,"poe_power":"1.70"},
   {"port_idx":20,"name":"ap","port_poe":true,"poe_enable":true,"poe_power":"9.00"},
   {"port_idx":21,"name":"old","port_poe":true,"poe_enable":true,"poe_power":"2.00"}]}]}`

const poeLive = `{"meta":{"rc":"ok"},"data":[
 {"mac":"c1","ip":"192.0.2.5","name":"nano5","is_wired":true,"sw_mac":"aa:aa","sw_port":13},
 {"mac":"c2","ip":"192.0.2.6","hostname":"jet","is_wired":true,"sw_mac":"aa:aa","sw_port":5},
 {"mac":"c3","ip":"192.0.2.7","is_wired":true,"sw_mac":"aa:aa","sw_port":20},
 {"mac":"c4","ip":"192.0.2.8","is_wired":true,"sw_mac":"aa:aa","sw_port":20},
 {"mac":"w1","ip":"192.0.2.9","is_wired":false,"ap_mac":"bb:bb"}]}`

const poeKnown = `{"meta":{"rc":"ok"},"data":[
 {"mac":"c1","last_ip":"192.0.2.5","is_wired":true,"last_uplink_mac":"aa:aa","last_uplink_remote_port":13},
 {"mac":"g1","last_ip":"192.0.2.30","name":"hung","is_wired":true,"last_uplink_mac":"aa:aa","last_uplink_remote_port":21,"last_seen":200},
 {"mac":"g0","last_ip":"192.0.2.30","is_wired":true,"last_uplink_mac":"aa:aa","last_uplink_remote_port":5,"last_seen":100}]}`

func TestPoEPortsAndCycle(t *testing.T) {
	var cmd map[string]any
	mux := http.NewServeMux()
	serve := func(path, body string) {
		mux.HandleFunc("GET /proxy/network/api/s/default"+path, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) })
	}
	serve("/stat/device", poeDevices)
	serve("/stat/sta", poeLive)
	serve("/rest/user", poeKnown)
	mux.HandleFunc("POST /proxy/network/api/s/default/cmd/devmgr", func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&cmd)
		io.WriteString(w, `{"meta":{"rc":"ok"},"data":[]}`)
	})
	ts := httptest.NewTLSServer(mux)
	defer ts.Close()
	cl, _ := New(ts.URL, "key", "", false)

	ports, err := cl.PoEPorts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]PoEClient{}
	for _, p := range ports {
		by[p.IP] = p
	}
	if p := by["192.0.2.5"]; !p.Delivering || p.Watts != 1.7 || p.Port != 13 || p.Others != 0 || !p.Online || p.SwitchName != "Switch" {
		t.Errorf("nano5 = %+v", p)
	}
	if p := by["192.0.2.6"]; p.Delivering || p.Port != 5 || !p.Matches("JET") {
		t.Errorf("jet = %+v", p)
	}
	if p := by["192.0.2.7"]; p.Others != 1 {
		t.Errorf("shared port: %+v", p)
	}
	if _, ok := by["192.0.2.9"]; ok {
		t.Error("wireless clients have no switch port of their own")
	}
	// Offline client: the most recently seen owner of the address wins.
	if p := by["192.0.2.30"]; p.Online || p.Port != 21 || !p.Delivering {
		t.Errorf("hung = %+v", p)
	}

	if err := cl.CyclePoE(context.Background(), "aa:aa", 13); err != nil {
		t.Fatal(err)
	}
	if cmd["cmd"] != "power-cycle" || cmd["mac"] != "aa:aa" || cmd["port_idx"] != float64(13) {
		t.Errorf("cmd = %v", cmd)
	}
	if err := cl.CyclePoE(context.Background(), "", 0); err == nil {
		t.Error("empty target must be refused")
	}
}
