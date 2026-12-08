package tlspin

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func get(t *testing.T, dir string, srv *httptest.Server) error {
	t.Helper()
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: Config(dir, HostPort(srv.URL))}}
	resp, err := c.Get(srv.URL)
	if err == nil {
		resp.Body.Close()
	}
	return err
}

func TestFirstUseThenChange(t *testing.T) {
	dir := t.TempDir()
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	a := httptest.NewTLSServer(ok)
	defer a.Close()
	file := File(dir, HostPort(a.URL))

	if err := get(t, dir, a); err != nil {
		t.Fatalf("first contact: %v", err)
	}
	pin, err := os.ReadFile(file)
	if err != nil || !strings.HasPrefix(string(pin), "sha256//") {
		t.Fatalf("pin file: %q, %v", pin, err)
	}
	if st, _ := os.Stat(file); st.Mode().Perm() != 0o600 {
		t.Errorf("pin file mode %o, want 600", st.Mode().Perm())
	}
	if err := get(t, dir, a); err != nil {
		t.Fatalf("same key again: %v", err)
	}
	// Another key behind the same pin file: a recorded pin that does not match.
	if err := os.WriteFile(file, []byte("sha256//AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := get(t, dir, a); !errors.Is(err, ErrChanged) {
		t.Fatalf("changed key: got %v, want ErrChanged", err)
	}
	// Deleting the file is how a wanted change is accepted.
	os.Remove(file)
	if err := get(t, dir, a); err != nil {
		t.Fatalf("after deleting the pin: %v", err)
	}
}

func TestNames(t *testing.T) {
	for in, want := range map[string]string{
		"https://192.0.2.5":           "192.0.2.5:443",
		"https://unifi.example:8443/": "unifi.example:8443",
		"http://192.0.2.5":            "",
		"192.0.2.5":                   "",
	} {
		if got := HostPort(in); got != want {
			t.Errorf("HostPort(%q) = %q, want %q", in, got, want)
		}
	}
	// The same name the shell library gives: tr -c 'A-Za-z0-9._-' '_' on "<host>_<port>".
	if got := File("/d", "192.0.2.5:443"); got != "/d/tls-pin-192.0.2.5_443" {
		t.Errorf("File = %q", got)
	}
	if got := File("/d", "[2001:db8::1]:8443"); got != "/d/tls-pin-2001_db8__1_8443" {
		t.Errorf("File = %q", got)
	}
}
