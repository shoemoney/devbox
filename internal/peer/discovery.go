package peer

import (
	"bytes"
	"encoding/binary"
	"net"
	"strconv"
	"time"
)

const discoveryAddress = "239.255.42.99:21037"
const announceBytes = 38 // magic(4), opaque hub scope(16), device ID(16), TLS port(2)

func (m *Manager) announcement() []byte {
	b := make([]byte, announceBytes)
	copy(b, "DBL1")
	copy(b[4:20], m.scope[:])
	copy(b[20:36], m.id.Fingerprint())
	binary.BigEndian.PutUint16(b[36:], uint16(m.listener.Addr().(*net.TCPAddr).Port))
	return b
}
func (m *Manager) discover(b []byte, from *net.UDPAddr) bool {
	if len(b) != announceBytes || !bytes.Equal(b[:4], []byte("DBL1")) || !bytes.Equal(b[4:20], m.scope[:]) || from.IP.To4() == nil || from.IP.IsMulticast() || from.IP.IsUnspecified() {
		return false
	}
	id := string(b[20:36])
	port := binary.BigEndian.Uint16(b[36:])
	if id == m.id.Fingerprint() || port == 0 {
		return false
	}
	// Ignore unknown identities before allocating a peer slot. Membership and
	// certificate pins, rather than these spoofable announcements, establish trust.
	known := false
	for _, s := range m.shares {
		s.mu.Lock()
		for _, p := range s.value.Devices {
			if p.ID == id {
				known = true
				break
			}
		}
		s.mu.Unlock()
		if known {
			break
		}
	}
	if !known {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	old, exists := m.endpoints[id]
	if !exists && len(m.endpoints) >= maxPeers {
		for k, e := range m.endpoints {
			if time.Since(e.seen) > time.Minute {
				delete(m.endpoints, k)
			}
		}
		if len(m.endpoints) >= maxPeers {
			return false
		}
	}
	// Preserve quarantine across announcements so bad peers cannot bypass it.
	m.endpoints[id] = endpoint{addr: net.JoinHostPort(from.IP.String(), strconv.Itoa(int(port))), seen: time.Now(), banned: old.banned}
	return !exists
}
func (m *Manager) startDiscovery() error {
	group, err := net.ResolveUDPAddr("udp4", discoveryAddress)
	if err != nil {
		return err
	}
	m.udp, err = net.ListenMulticastUDP("udp4", nil, group)
	if err != nil {
		return err
	}
	_ = m.udp.SetReadBuffer(4096)
	// Separate send socket preserves multicast loopback, allowing two isolated
	// daemons on one host too. The OS multicast default TTL is one (link local).
	m.sender, err = net.DialUDP("udp4", nil, group)
	if err != nil {
		return err
	}
	announce := m.announcement()
	m.wg.Add(2)
	go func() {
		defer m.wg.Done()
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		_, _ = m.sender.Write(announce)
		for {
			select {
			case <-m.done:
				return
			case <-ticker.C:
				_, _ = m.sender.Write(announce)
			}
		}
	}()
	go func() {
		defer m.wg.Done()
		b := make([]byte, 512)
		lastReply := time.Time{}
		for {
			n, from, err := m.udp.ReadFromUDP(b)
			if err != nil {
				return
			}
			if m.discover(b[:n], from) && time.Since(lastReply) > time.Second {
				_, _ = m.sender.Write(announce)
				lastReply = time.Now()
			}
		}
	}()
	return nil
}
