package tlspin

import (
	"net/http"
	"os"
	"testing"
)

// Manual: PIN_URL=https://<host> PIN_DIR=<dir holding a pin recorded by the shell library>
func TestInteropManual(t *testing.T) {
	u, dir := os.Getenv("PIN_URL"), os.Getenv("PIN_DIR")
	if u == "" || dir == "" {
		t.Skip("PIN_URL and PIN_DIR not set")
	}
	before, _ := os.ReadFile(File(dir, HostPort(u)))
	if len(before) == 0 {
		t.Fatalf("no pin recorded at %s", File(dir, HostPort(u)))
	}
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: Config(dir, HostPort(u))}}
	resp, err := c.Get(u)
	if err != nil {
		t.Fatalf("the Go check refuses a key the shell library recorded: %v", err)
	}
	resp.Body.Close()
}
