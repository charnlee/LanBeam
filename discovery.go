package main

import (
	"encoding/json"
	"net"
	"sort"
	"sync"
	"time"
)

const (
	discoveryPort = 45677
	appTag        = "lanbeam"
	peerTTL       = 12 * time.Second
	announceEvery = 3 * time.Second
)

// Peer 是局域网中发现的另一台运行 LanBeam 的设备。
type Peer struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	OS       string `json:"os"`
	IP       string `json:"ip"`
	Port     int    `json:"port"`
	Manual   bool   `json:"manual"`
	lastSeen time.Time
}

type packet struct {
	App  string `json:"app"`
	Type string `json:"type"` // hello | reply | bye
	ID   string `json:"id"`
	Name string `json:"name"`
	OS   string `json:"os"`
	Port int    `json:"port"`
}

type Discovery struct {
	self     func() packet
	onChange func()
	conn     *net.UDPConn
	target   int

	mu    sync.Mutex
	peers map[string]*Peer
	done  chan struct{}
}

func NewDiscovery(port int, self func() packet, onChange func()) (*Discovery, error) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{Port: port})
	if err != nil {
		// 端口被占用时退化为临时端口：仍能广播，并接收别人的单播回复。
		conn, err = net.ListenUDP("udp4", &net.UDPAddr{Port: 0})
		if err != nil {
			return nil, err
		}
	}
	return &Discovery{
		self:     self,
		onChange: onChange,
		conn:     conn,
		target:   port,
		peers:    map[string]*Peer{},
		done:     make(chan struct{}),
	}, nil
}

func (d *Discovery) Start() {
	go d.readLoop()
	go d.tickLoop()
	d.Announce()
}

func (d *Discovery) Close() {
	select {
	case <-d.done:
		return
	default:
	}
	for _, ip := range broadcastAddrs() {
		d.send("bye", &net.UDPAddr{IP: ip, Port: d.target})
	}
	close(d.done)
	d.conn.Close()
}

func (d *Discovery) send(typ string, addr *net.UDPAddr) {
	p := d.self()
	p.App, p.Type = appTag, typ
	b, _ := json.Marshal(p)
	d.conn.WriteToUDP(b, addr)
}

func (d *Discovery) Announce() {
	for _, ip := range broadcastAddrs() {
		d.send("hello", &net.UDPAddr{IP: ip, Port: d.target})
	}
}

func (d *Discovery) readLoop() {
	buf := make([]byte, 4096)
	for {
		n, src, err := d.conn.ReadFromUDP(buf)
		if err != nil {
			select {
			case <-d.done:
				return
			default:
				time.Sleep(100 * time.Millisecond)
				continue
			}
		}
		var p packet
		if json.Unmarshal(buf[:n], &p) != nil || p.App != appTag || p.ID == "" || p.ID == d.self().ID {
			continue
		}
		switch p.Type {
		case "hello", "reply":
			isNew := d.upsert(Peer{ID: p.ID, Name: p.Name, OS: p.OS, IP: src.IP.String(), Port: p.Port})
			// 新设备要立刻回应；对方若没绑定到标准端口（收不到广播），每次都单播回应以维持在线状态。
			if p.Type == "hello" && (isNew || src.Port != d.target) {
				d.send("reply", src)
			}
		case "bye":
			d.remove(p.ID, false)
		}
	}
}

func (d *Discovery) tickLoop() {
	t := time.NewTicker(announceEvery)
	defer t.Stop()
	for {
		select {
		case <-d.done:
			return
		case <-t.C:
			d.Announce()
			d.prune()
		}
	}
}

// upsert 记录设备，返回是否为新设备。
func (d *Discovery) upsert(p Peer) bool {
	d.mu.Lock()
	old, ok := d.peers[p.ID]
	changed := !ok || old.Name != p.Name || old.IP != p.IP || old.Port != p.Port || old.OS != p.OS
	if ok {
		p.Manual = p.Manual || old.Manual
	}
	p.lastSeen = time.Now()
	d.peers[p.ID] = &p
	d.mu.Unlock()
	if changed {
		d.onChange()
	}
	return !ok
}

func (d *Discovery) AddManual(p Peer) {
	p.Manual = true
	d.upsert(p)
}

func (d *Discovery) remove(id string, force bool) {
	d.mu.Lock()
	p, ok := d.peers[id]
	if ok && (force || !p.Manual) {
		delete(d.peers, id)
	}
	d.mu.Unlock()
	if ok {
		d.onChange()
	}
}

func (d *Discovery) prune() {
	d.mu.Lock()
	changed := false
	for id, p := range d.peers {
		if !p.Manual && time.Since(p.lastSeen) > peerTTL {
			delete(d.peers, id)
			changed = true
		}
	}
	d.mu.Unlock()
	if changed {
		d.onChange()
	}
}

func (d *Discovery) Get(id string) (Peer, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	p, ok := d.peers[id]
	if !ok {
		return Peer{}, false
	}
	return *p, true
}

func (d *Discovery) List() []Peer {
	d.mu.Lock()
	out := make([]Peer, 0, len(d.peers))
	for _, p := range d.peers {
		out = append(out, *p)
	}
	d.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func broadcastAddrs() []net.IP {
	out := []net.IP{net.IPv4bcast}
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || ifc.Flags&net.FlagBroadcast == 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipn.IP.To4()
			if ip4 == nil {
				continue
			}
			mask := ipn.Mask
			if len(mask) == 16 {
				mask = mask[12:]
			}
			b := make(net.IP, 4)
			for i := 0; i < 4; i++ {
				b[i] = ip4[i] | ^mask[i]
			}
			out = append(out, b)
		}
	}
	return out
}

func localIPs() []string {
	var out []string
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok {
				if ip4 := ipn.IP.To4(); ip4 != nil && !ip4.IsLinkLocalUnicast() {
					out = append(out, ip4.String())
				}
			}
		}
	}
	return out
}
