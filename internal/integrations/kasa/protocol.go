package kasa

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"time"
)

// TP-Link Kasa smart-home local protocol. Devices listen on TCP/UDP 9999 and
// speak JSON obfuscated with an "autokey" XOR cipher (no auth, no cloud). UDP is
// header-less; TCP frames the payload with a 4-byte big-endian length. This is
// the whole protocol for Kasa plugs/switches/bulbs — Tapo is a different beast.
//
// ponytail: covers on/off + state read. Brightness/colour/energy exist in the
// same protocol; add the commands if/when they're wanted.

const (
	kasaPort   = "9999"
	xorKeyInit = 0xAB // 171
	queryInfo  = `{"system":{"get_sysinfo":{}}}`
)

// encryptTCP frames a command for the TCP socket (4-byte length + ciphertext).
func encryptTCP(plain string) []byte {
	b := []byte(plain)
	out := make([]byte, 4+len(b))
	binary.BigEndian.PutUint32(out[:4], uint32(len(b)))
	key := byte(xorKeyInit)
	for i := range b {
		key = b[i] ^ key // cipher byte becomes the next key (autokey)
		out[4+i] = key
	}
	return out
}

// encryptUDP is the same cipher without the length header (for broadcast/probe).
func encryptUDP(plain string) []byte {
	b := []byte(plain)
	out := make([]byte, len(b))
	key := byte(xorKeyInit)
	for i := range b {
		key = b[i] ^ key
		out[i] = key
	}
	return out
}

// decrypt reverses the autokey XOR (used for both TCP body and UDP payloads).
func decrypt(buf []byte) string {
	out := make([]byte, len(buf))
	key := byte(xorKeyInit)
	for i := range buf {
		out[i] = buf[i] ^ key
		key = buf[i]
	}
	return string(out)
}

// sysinfo is the slice of get_sysinfo we care about: identity, on/off state, and
// whether it's a bulb (light_state) or a relay device (relay_state).
type sysinfo struct {
	System struct {
		Info struct {
			Alias      string `json:"alias"`
			Model      string `json:"model"`
			DeviceID   string `json:"deviceId"`
			RelayState *int   `json:"relay_state"`
			LightState *struct {
				OnOff int `json:"on_off"`
			} `json:"light_state"`
		} `json:"get_sysinfo"`
	} `json:"system"`
}

func (s sysinfo) toDevice(host string) device {
	in := s.System.Info
	d := device{ID: in.DeviceID, Alias: in.Alias, Model: in.Model, Host: host, Kind: "plug"}
	if d.Alias == "" {
		d.Alias = in.Model
	}
	if in.LightState != nil {
		d.Kind = "bulb"
		d.On = in.LightState.OnOff == 1
	} else if in.RelayState != nil {
		d.On = *in.RelayState == 1
	}
	return d
}

// onOffCmd returns the JSON command that turns a device of the given kind on/off.
func onOffCmd(kind string, on bool) string {
	state := 0
	if on {
		state = 1
	}
	if kind == "bulb" {
		return `{"smartlife.iot.smartbulb.lightingservice":{"transition_light_state":{"on_off":` + itoa(state) + `}}}`
	}
	return `{"system":{"set_relay_state":{"state":` + itoa(state) + `}}}`
}

func itoa(i int) string {
	if i == 1 {
		return "1"
	}
	return "0"
}

// sendCmd opens a TCP connection to a device and sends one command, returning
// the decrypted JSON reply.
func sendCmd(host, cmd string, timeout time.Duration) (string, error) {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, kasaPort), timeout)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if _, err := conn.Write(encryptTCP(cmd)); err != nil {
		return "", err
	}
	var hdr [4]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return "", err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n == 0 || n > 1<<20 { // sanity bound; real replies are a few hundred bytes
		return "", io.ErrUnexpectedEOF
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(conn, body); err != nil {
		return "", err
	}
	return decrypt(body), nil
}

// discover finds Kasa devices by sweeping the local /24 subnet(s) with a unicast
// get_sysinfo probe and collecting the replies until timeout. A unicast sweep
// avoids needing SO_BROADCAST (not exposed by stdlib) and is trivial on a /24.
//
// ponytail: naive /24 sweep (254 probes per interface). If a LAN ever uses a
// bigger subnet, switch to a directed broadcast via x/net/ipv4.
func discover(timeout time.Duration) ([]device, error) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	probe := encryptUDP(queryInfo)
	for _, ip := range subnetHosts() {
		_, _ = conn.WriteToUDP(probe, &net.UDPAddr{IP: ip, Port: 9999})
	}

	_ = conn.SetReadDeadline(time.Now().Add(timeout))
	found := map[string]device{}
	buf := make([]byte, 4096)
	for {
		n, addr, err := conn.ReadFromUDP(buf)
		if err != nil {
			break // deadline reached
		}
		var si sysinfo
		if json.Unmarshal([]byte(decrypt(buf[:n])), &si) != nil {
			continue
		}
		d := si.toDevice(addr.IP.String())
		if d.ID != "" {
			found[d.ID] = d
		}
	}

	out := make([]device, 0, len(found))
	for _, d := range found {
		out = append(out, d)
	}
	return out, nil
}

// subnetHosts returns every host address in the /24 of each up, non-loopback,
// private IPv4 interface (deduped by network).
func subnetHosts() []net.IP {
	seen := map[string]bool{}
	var out []net.IP
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipnet.IP.To4()
			if ip4 == nil || !ip4.IsPrivate() {
				continue
			}
			netKey := net.IPv4(ip4[0], ip4[1], ip4[2], 0).String()
			if seen[netKey] {
				continue
			}
			seen[netKey] = true
			for h := 1; h <= 254; h++ {
				out = append(out, net.IPv4(ip4[0], ip4[1], ip4[2], byte(h)))
			}
		}
	}
	return out
}
