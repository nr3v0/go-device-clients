package jetkvm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseMetrics(t *testing.T) {
	m := ParseMetrics(strings.NewReader("# HELP x\njetkvm_dc_power_state 1\njetkvm_dc_power_watts 12.5\njetkvm_build_info{version=\"0.5.1\"} 1\ngo_goroutines 9\n"))
	if m["jetkvm_dc_power_state"] != 1 || m["jetkvm_dc_power_watts"] != 12.5 || len(m) != 2 {
		t.Fatalf("got %v", m)
	}
}

func TestDCOn(t *testing.T) {
	body := "jetkvm_dc_power_state 0\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pw, ok := r.BasicAuth(); !ok || pw != "pw" { // newer firmware: metrics behind Basic auth
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(body))
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "pw", false)
	on, err := c.DCOn(context.Background())
	if err != nil || on {
		t.Fatalf("on=%v err=%v", on, err)
	}
	body = "jetkvm_other 1\n"
	if _, err := c.DCOn(context.Background()); err != ErrNoDC {
		t.Fatalf("want ErrNoDC, got %v", err)
	}
	bad, _ := New(srv.URL, "wrong", false)
	if _, err := bad.DCOn(context.Background()); err == nil {
		t.Fatal("wrong password accepted")
	}
}

func TestParseSequence(t *testing.T) {
	steps, err := ParseSequence([]string{"KpDeletex3", "wait:500", "Left", "Ctrl+Alt+Delete", "0x3a", "x", "F11"})
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 9 {
		t.Fatalf("want 9 steps, got %d", len(steps))
	}
	if steps[0].Keys[0] != 0x63 || steps[3].Wait != 500*time.Millisecond || steps[4].Keys[0] != 0x50 {
		t.Fatalf("got %+v", steps)
	}
	if steps[5].Modifier != 0x05 || steps[5].Keys[0] != 0x4C || steps[6].Keys[0] != 0x3A || steps[7].Keys[0] != 0x1B || steps[8].Keys[0] != 0x44 {
		t.Fatalf("got %+v", steps[5:])
	}
	for _, bad := range [][]string{{"NoSuchKey"}, {"Hyper+a"}, {"wait:abc"}} {
		if _, err := ParseSequence(bad); err == nil {
			t.Fatalf("%v accepted", bad)
		}
	}
}

func TestSendKeys(t *testing.T) {
	var calls []string
	rpc := RPC(func(method string, p map[string]any) (rawJSON, error) {
		calls = append(calls, method)
		return nil, nil
	})
	steps, _ := ParseSequence([]string{"Enter", "wait:1", "Up"})
	if err := SendKeys(rpc, steps, 0, 0); err != nil || len(calls) != 4 {
		t.Fatalf("err=%v calls=%v", err, calls)
	}
}

func TestParseMetricsAndBuild(t *testing.T) {
	in := "jetkvm_build_info{branch=\"main\",revision=\"abc\",version=\"0.5.10\"} 1\njetkvm_dc_power_watts 12.5\nother 1\n"
	vals, build := ParseMetricsAndBuild(strings.NewReader(in))
	if vals["jetkvm_dc_power_watts"] != 12.5 || len(vals) != 1 {
		t.Errorf("vals = %v", vals)
	}
	if build["version"] != "0.5.10" || build["branch"] != "main" || build["revision"] != "abc" {
		t.Errorf("build = %v", build)
	}
}

// Firmware 0.5.12 over HTTPS sets "__Secure-authToken" instead of "authToken";
// the logout (like the signalling request) must send it back under that name.
func TestLoginCookieNames(t *testing.T) {
	for _, name := range []string{"authToken", "__Secure-authToken"} {
		var gotLogout string
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/auth/login-local":
				http.SetCookie(w, &http.Cookie{Name: name, Value: "tok", Path: "/", HttpOnly: true, Secure: true})
				w.Write([]byte(`{"message":"Login successful"}`))
			case "/auth/logout":
				if ck, err := r.Cookie(name); err == nil {
					gotLogout = ck.Value
				}
			}
		}))
		c, _ := New(srv.URL, "pw", false)
		ck, err := c.login(context.Background())
		if err != nil || ck == nil || ck.Name != name || ck.Value != "tok" {
			t.Fatalf("%s: cookie=%v err=%v", name, ck, err)
		}
		c.logout(ck)
		if gotLogout != "tok" {
			t.Fatalf("%s: logout did not send the cookie back", name)
		}
		srv.Close()
	}
}

func TestLoginWithoutCookie(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "other", Value: "x"})
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "pw", false)
	if _, err := c.login(context.Background()); err == nil || !strings.Contains(err.Error(), "no session cookie") {
		t.Fatalf("want 'no session cookie', got %v", err)
	}
}
