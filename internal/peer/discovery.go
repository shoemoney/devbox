package peer

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"net"
	"strconv"
	"time"
)

const discoveryAddress = "239.255.42.99:21037"
const announceBytes = 38 // magic(4), rotating share token(16), rotating device token(16), TLS port(2)

// Tokens rotate each minute and cannot be linked across rosters without the
// hub-issued share key. Adjacent epochs tolerate discovery clock skew.
func discoveryToken(key []byte, epoch int64, id string) []byte {
	mac := hmac.New(sha256.New, key)
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(epoch))
	mac.Write(b[:])
	mac.Write([]byte(id))
	return mac.Sum(nil)[:16]
}
func (m *Manager) announcements() [][]byte {
	var packets [][]byte
	for share := range m.shares {
		r, err := m.roster(share)
		if err != nil || len(r.DiscoveryKey) != 32 {
			continue
		}
		epoch := time.Now().Unix() / 60
		b := make([]byte, announceBytes)
		copy(b, "DBL2")
		copy(b[4:20], discoveryToken(r.DiscoveryKey, epoch, "scope"))
		copy(b[20:36], discoveryToken(r.DiscoveryKey, epoch, m.id.Fingerprint()))
		binary.BigEndian.PutUint16(b[36:], uint16(m.listener.Addr().(*net.TCPAddr).Port))
		packets = append(packets, b)
	}
	return packets
}
func (m *Manager) announcement() []byte {
	packets := m.announcements()
	if len(packets) == 0 {
		return nil
	}
	return packets[0]
}
func (m *Manager) discover(b []byte, from *net.UDPAddr) bool {
	if len(b) != announceBytes || !bytes.Equal(b[:4], []byte("DBL2")) || from.IP.To4() == nil || from.IP.IsMulticast() || from.IP.IsUnspecified() {
		return false
	}
	port := binary.BigEndian.Uint16(b[36:])
	if port == 0 {
		return false
	}
	id := ""
	for _, s := range m.shares {
		s.mu.Lock()
		if s.value.Expires > time.Now().Unix() && len(s.value.DiscoveryKey) == 32 {
			for epoch := time.Now().Unix()/60 - 1; epoch <= time.Now().Unix()/60+1; epoch++ {
				if !hmac.Equal(b[4:20], discoveryToken(s.value.DiscoveryKey, epoch, "scope")) {
					continue
				}
				for _, p := range s.value.Devices {
					if hmac.Equal(b[20:36], discoveryToken(s.value.DiscoveryKey, epoch, p.ID)) {
						id = p.ID
						break
					}
				}
			}
		}
		s.mu.Unlock()
		if id != "" {
			break
		}
	}
	if id == "" || id == m.id.Fingerprint() {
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
	announce := func() {
		for _, packet := range m.announcements() {
			_, _ = m.sender.Write(packet)
		}
	}
	m.wg.Add(2)
	go func() {
		defer m.wg.Done()
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		announce()
		for {
			select {
			case <-m.done:
				return
			case <-ticker.C:
				announce()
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
				announce()
				lastReply = time.Now()
			}
		}
	}()
	return nil
}
