// Package tlspin checks a TLS server by the key it presented the first time: trust on first
// use, like SSH's known_hosts. Devices with self-signed certificates have no CA to check
// against; this at least notices when a device's key changes.
//
// The pin of a host is one small file, <dir>/tls-pin-<host>_<port>, holding
// "sha256//<base64 of the SHA-256 of the certificate's public key>", the form curl's
// --pinnedpubkey takes. Shell code and Go code can therefore share the files.
package tlspin

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// HostPort returns "host:port" for an https URL (port 443 when none is given), or "" for
// anything that is not https.
func HostPort(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	return net.JoinHostPort(u.Hostname(), port)
}

// File is the path of the pin file for hostport in dir.
func File(dir, hostport string) string {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		host, port = hostport, "443"
	}
	name := strings.Map(func(r rune) rune {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			return r
		}
		return '_'
	}, host+"_"+port)
	return filepath.Join(dir, "tls-pin-"+name)
}

// ErrChanged is returned (wrapped) when a host presents another key than the recorded one.
var ErrChanged = errors.New("the host presents another TLS key than at first contact")

// Config returns a TLS configuration for connections to hostport. The certificate chain is
// not verified. The first connection records the key in dir; later connections fail with
// ErrChanged when the key differs. After a wanted certificate change, delete File(dir, hostport).
func Config(dir, hostport string) *tls.Config {
	file := File(dir, hostport)
	return &tls.Config{
		InsecureSkipVerify: true, // the pin below is the check
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("tlspin: the server sent no certificate")
			}
			sum := sha256.Sum256(cs.PeerCertificates[0].RawSubjectPublicKeyInfo)
			got := "sha256//" + base64.StdEncoding.EncodeToString(sum[:])
			want, err := os.ReadFile(file)
			if errors.Is(err, os.ErrNotExist) || (err == nil && strings.TrimSpace(string(want)) == "") {
				return record(file, got)
			}
			if err != nil {
				return fmt.Errorf("tlspin: %w", err)
			}
			if strings.TrimSpace(string(want)) != got {
				return fmt.Errorf("tlspin: %w (%s); if its certificate was replaced on purpose, delete %s", ErrChanged, hostport, file)
			}
			return nil
		},
	}
}

// record writes the pin unless another process got there first, in which case that one counts.
func record(file, pin string) error {
	tmp, err := os.CreateTemp(filepath.Dir(file), ".tls-pin-*")
	if err != nil {
		return fmt.Errorf("tlspin: cannot record the key: %w", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(pin + "\n"); err != nil {
		tmp.Close()
		return fmt.Errorf("tlspin: cannot record the key: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("tlspin: cannot record the key: %w", err)
	}
	if err := os.Link(tmp.Name(), file); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("tlspin: cannot record the key: %w", err)
	}
	have, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("tlspin: %w", err)
	}
	if strings.TrimSpace(string(have)) != pin {
		return fmt.Errorf("tlspin: %w; delete %s if that is expected", ErrChanged, file)
	}
	return nil
}
