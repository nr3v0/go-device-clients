# go-device-clients

Small Go clients for two devices, kept in one module so that every program that talks to them
shares one copy of the protocol code.

| Package | Device | What it does |
|---|---|---|
| `unifi` | UniFi Network controller | Reads PDU outlet state and power draw, switches outlet relays, reads PoE port state. API key login. |
| `tlspin` | any HTTPS device | Trust on first use for self-signed certificates: records a host's public-key hash in a file at first contact and refuses another key later. Same file format as curl's `--pinnedpubkey`. `PinTLS(dir)` on the `unifi` and `jetkvm` clients turns it on. |
| `jetkvm` | JetKVM | Power state and watts from `/metrics`; everything else (DC power, virtual media, key presses) over the JSON-RPC data channel the web UI uses. |

Used by [fakefish-ipmi](https://github.com/nr3v0/fakefish-ipmi) (`unifi-pdu`),
[fakefish-jetkvm](https://github.com/nr3v0/fakefish-jetkvm) (`jetkvmctl`) and a private dashboard.

## Use

```sh
go get github.com/nr3v0/go-device-clients@latest
```

```go
import "github.com/nr3v0/go-device-clients/jetkvm"

c, err := jetkvm.New("192.0.2.10", password, false)
on, err := c.DCOn(ctx) // from /metrics: opens no session
err = c.Session(ctx, func(call jetkvm.RPC) error {
	_, err := call("setDCPowerState", map[string]any{"enabled": true})
	return err
})
```

## Things to know

- A JetKVM keeps one login token and one WebRTC session. `Session` signs out any browser that is
  logged in to that device; `Metrics`, `DCOn` and `WaitDC` do not.
- Some JetKVM firmware wants the device password for `/metrics` too. `Metrics` retries with it
  when the first answer is 401. A rejected password is `jetkvm.ErrAuth`.
- No secret is read from disk or the environment here: callers pass the password or API key in.

## Changing it

1. `make test`
2. Commit, open a pull request, merge.
3. Tag `vX.Y.Z` on `main` and push the tag. Never move a tag: the Go proxy keeps the first copy.
4. In each consumer: `go get github.com/nr3v0/go-device-clients@vX.Y.Z && go mod tidy`.

To try an unreleased change in a consumer, add
`replace github.com/nr3v0/go-device-clients => ../go-device-clients` to its `go.mod` for the test
and remove it before committing.

Licence: Apache 2.0.
