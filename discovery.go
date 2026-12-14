package main

import (
	"encoding/json"
	"net"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	discoveryPort = 45677
	appTag        = "lanbeam"
	peerTTL       = 12 * time.Second
	announceEvery = 3 * time.Second
	learnedTTL    = 10 * time.Minute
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
	// learnedUntil：通过对方主动连接（而不是广播）得知的设备，在此之前即使收不到广播也保持在线。
	learnedUntil time.Time
}

// cleanPeer 清洗对方自报的信息：名称限长并去掉控制字符，系统只接受已知值。
func cleanPeer(p Peer) Peer {
	name := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.TrimSpace(p.Name))
	if r := []rune(name); len(r) > 64 {
		name = string(r[:64])
	}
	if name == "" {
		name = "未命名设备"
	}
	p.Name = name
	switch p.OS {
	case "darwin", "windows", "linux":
	default:
		p.OS = ""
	}
	return p
}

type packet struct {
	App  string `json:"app"`
	Type string `json:"type"` // hello | reply | bye
	ID   string `json:"id"`
	Name string `json:"name"`
	OS   string `json:"os"`
	Port int    `json:"port"`
	// IPs 只在 /api/ping 的回应里出现：本机的全部地址，用于确认多网卡设备的请求来源
	IPs []string `json:"ips,omitempty"`
}

type Discovery struct {
	self     func() packet
	onChange func()
	conn     *net.UDPConn
	target   int

	mu     sync.Mutex
	peers  map[string]*Peer
	moving map[string]bool // 正在核实地址变更的设备
	done   chan struct{}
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
		moving:   map[string]bool{},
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
		if json.Unmarshal(buf[:n], &p) != nil || p.App != appTag || !validID(p.ID) || p.ID == d.self().ID {
			continue
		}
		d.handle(p, src)
	}
}

func (d *Discovery) handle(p packet, src *net.UDPAddr) {
	ip := src.IP.String()
	switch p.Type {
	case "hello", "reply":
		peer := Peer{ID: p.ID, Name: p.Name, OS: p.OS, IP: ip, Port: p.Port}
		if old, ok := d.Get(p.ID); ok && old.IP != ip {
			// 已知设备换了地址：先确认旧地址已经不是它，防止别人广播同一个 ID 抢走地址
			d.verifyMove(old, peer)
			return
		}
		isNew := d.upsert(peer)
		// 新设备要立刻回应；对方若没绑定到标准端口（收不到广播），每次都单播回应以维持在线状态。
		if p.Type == "hello" && (isNew || src.Port != d.target) {
			d.send("reply", src)
		}
	case "bye":
		if old, ok := d.Get(p.ID); ok && old.IP == ip {
			d.remove(p.ID, false)
		}
	}
}

func (d *Discovery) verifyMove(old, moved Peer) {
	d.mu.Lock()
	if d.moving[old.ID] {
		d.mu.Unlock()
		return
	}
	d.moving[old.ID] = true
	d.mu.Unlock()
	go func() {
		defer func() {
			d.mu.Lock()
			delete(d.moving, old.ID)
			d.mu.Unlock()
		}()
		if pk, err := ping(old.IP, old.Port); err == nil && pk.ID == old.ID {
			return // 旧地址上的设备还在：忽略这次地址变更
		}
		moved.Manual = old.Manual
		d.upsert(moved)
	}()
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

// upsert 记录设备（来自广播或手动添加），返回是否为新设备。
func (d *Discovery) upsert(p Peer) bool {
	p = cleanPeer(p)
	d.mu.Lock()
	old, ok := d.peers[p.ID]
	changed := !ok || old.Name != p.Name || old.IP != p.IP || old.Port != p.Port || old.OS != p.OS
	if ok {
		p.Manual = p.Manual || old.Manual
		p.learnedUntil = old.learnedUntil
	}
	p.lastSeen = time.Now()
	d.peers[p.ID] = &p
	// 同一设备已经能通过广播 / 手动添加直接认识了，去掉之前“学到”的重复条目
	if lp, ok := d.peers[learnedPrefix+p.ID]; ok && lp.IP == p.IP {
		delete(d.peers, learnedPrefix+p.ID)
		changed = true
	}
	d.mu.Unlock()
	if changed {
		d.onChange()
	}
	return !ok
}

// Learn 记录主动联系过我们、但我们还不认识的设备（对方可能手动添加了我们，而广播在这个网络里不通），
// 让它在 learnedTTL 内保持在线，以便回传。已知设备不会被改写，防止别人冒用 ID 改掉地址。
func (d *Discovery) Learn(p Peer) bool {
	p = cleanPeer(p)
	d.mu.Lock()
	if _, ok := d.peers[p.ID]; ok {
		d.mu.Unlock()
		return false
	}
	now := time.Now()
	p.lastSeen, p.learnedUntil = now, now.Add(learnedTTL)
	d.peers[p.ID] = &p
	d.mu.Unlock()
	d.onChange()
	return true
}

// Touch 为通过主动联系得知的设备续期（仅当来源 IP 与记录一致）。
func (d *Discovery) Touch(id, ip string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if p, ok := d.peers[id]; ok && !p.learnedUntil.IsZero() && p.IP == ip {
		p.learnedUntil = time.Now().Add(learnedTTL)
	}
}

func (d *Discovery) Has(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, ok := d.peers[id]
	return ok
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
		if !p.Manual && time.Since(p.lastSeen) > peerTTL && time.Now().After(p.learnedUntil) {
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
