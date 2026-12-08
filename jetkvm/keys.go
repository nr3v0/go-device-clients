package jetkvm

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Step is one element of a key sequence: either a pause or a key press.
type Step struct {
	Wait     time.Duration // > 0: pause, nothing sent
	Modifier byte
	Keys     []byte
}

// USB HID usage IDs (keyboard page).
var keyCodes = map[string]byte{
	"enter": 0x28, "return": 0x28, "esc": 0x29, "escape": 0x29, "backspace": 0x2A, "tab": 0x2B, "space": 0x2C,
	"insert": 0x49, "home": 0x4A, "pageup": 0x4B, "delete": 0x4C, "del": 0x4C, "end": 0x4D, "pagedown": 0x4E,
	"right": 0x4F, "left": 0x50, "down": 0x51, "up": 0x52,
	// Keypad "." / Del. The old jetkvm_client used this code for "send-del"
	// because 0x4C did not get these machines into setup.
	"kpdelete": 0x63, "kpdel": 0x63, "kpenter": 0x58,
}

var modBits = map[string]byte{
	"ctrl": 0x01, "control": 0x01, "shift": 0x02, "alt": 0x04, "meta": 0x08, "win": 0x08, "super": 0x08,
	"rctrl": 0x10, "rshift": 0x20, "ralt": 0x40, "altgr": 0x40, "rmeta": 0x80,
}

func init() {
	for i := 0; i < 26; i++ {
		keyCodes[string(rune('a'+i))] = byte(0x04 + i)
	}
	for i := 1; i <= 9; i++ {
		keyCodes[strconv.Itoa(i)] = byte(0x1E + i - 1)
	}
	keyCodes["0"] = 0x27
	for i := 1; i <= 12; i++ {
		keyCodes["f"+strconv.Itoa(i)] = byte(0x3A + i - 1)
	}
}

// ParseSequence turns tokens into steps. A token is one of:
//
//	wait:<ms>            pause
//	<Key>                a key name (Delete, F11, Up, Enter, a, 7 ...) or 0xNN
//	<Mod>+<Mod>+<Key>    a chord, e.g. Ctrl+Alt+Delete
//	<Key>x<N>            the same press N times, e.g. Downx3
func ParseSequence(tokens []string) ([]Step, error) {
	var out []Step
	for _, tok := range tokens {
		if tok == "" {
			continue
		}
		low := strings.ToLower(tok)
		if ms, ok := strings.CutPrefix(low, "wait:"); ok {
			n, err := strconv.Atoi(ms)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("bad wait %q", tok)
			}
			out = append(out, Step{Wait: time.Duration(n) * time.Millisecond})
			continue
		}
		count := 1
		if i := strings.LastIndex(low, "x"); i > 0 {
			if n, err := strconv.Atoi(low[i+1:]); err == nil && n > 0 && n <= 100 {
				// "0x63" is a raw code, not the key "0" 63 times: only split off a
				// repeat when the whole token is not a key by itself.
				if _, err := keyCode(low); err != nil {
					low, count = low[:i], n
				}
			}
		}
		var st Step
		parts := strings.Split(low, "+")
		for i, p := range parts {
			if i < len(parts)-1 {
				bit, ok := modBits[p]
				if !ok {
					return nil, fmt.Errorf("unknown modifier %q in %q", p, tok)
				}
				st.Modifier |= bit
				continue
			}
			code, err := keyCode(p)
			if err != nil {
				return nil, fmt.Errorf("%w in %q", err, tok)
			}
			st.Keys = []byte{code}
		}
		for i := 0; i < count; i++ {
			out = append(out, st)
		}
	}
	return out, nil
}

func keyCode(name string) (byte, error) {
	if c, ok := keyCodes[name]; ok {
		return c, nil
	}
	// A raw code is exactly two hex digits (0x63). "0x3" stays the key "0" three times.
	if strings.HasPrefix(name, "0x") && len(name) == 4 {
		if n, err := strconv.ParseUint(name[2:], 16, 8); err == nil {
			return byte(n), nil
		}
	}
	return 0, fmt.Errorf("unknown key %q", name)
}

// SendKeys plays steps over an open session: press, hold, release, gap.
func SendKeys(call RPC, steps []Step, hold, gap time.Duration) error {
	for _, s := range steps {
		if s.Wait > 0 {
			time.Sleep(s.Wait)
			continue
		}
		keys := make([]int, len(s.Keys)) // []byte would be marshalled as base64
		for i, k := range s.Keys {
			keys[i] = int(k)
		}
		if _, err := call("keyboardReport", map[string]any{"modifier": int(s.Modifier), "keys": keys}); err != nil {
			return err
		}
		time.Sleep(hold)
		if _, err := call("keyboardReport", map[string]any{"modifier": 0, "keys": []int{}}); err != nil {
			return err
		}
		time.Sleep(gap)
	}
	return nil
}
