package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const defaultHTTPPort = 45678

type Config struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	SaveDir      string `json:"saveDir"`
	AutoCopy     bool   `json:"autoCopy"`
	ConfirmFiles bool   `json:"confirmFiles"`
	Notify       bool   `json:"notify"`
}

type Transfer struct {
	ID     string `json:"id"`
	Dir    string `json:"dir"` // send | recv
	PeerID string `json:"peerId"`
	Peer   string `json:"peer"`
	Title  string `json:"title"`
	Count  int    `json:"count"`
	Size   int64  `json:"size"`
	Done   int64  `json:"done"`
	Status string `json:"status"` // waiting | running | done | error | rejected | canceled
	Path   string `json:"path"`
	Error  string `json:"error"`
	Time   int64  `json:"time"`
}

type tracker struct {
	mu   sync.Mutex
	t    Transfer
	last time.Time
	emit func(string, any)
}

func newTracker(t Transfer, emit func(string, any)) *tracker {
	t.Time = time.Now().UnixMilli()
	k := &tracker{t: t, emit: emit}
	emit("transfer", t)
	return k
}

// 事件在持有锁时发出，保证前端收到的顺序与状态变化一致（不会在“已取消”之后又收到“进行中”）。
func (k *tracker) add(n int64) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.t.Done += n
	if k.t.Status != "running" && k.t.Status != "waiting" {
		return
	}
	if now := time.Now(); now.Sub(k.last) > 200*time.Millisecond {
		k.last = now
		k.emit("transfer", k.t)
	}
}

func (k *tracker) update(f func(t *Transfer)) {
	k.mu.Lock()
	defer k.mu.Unlock()
	f(&k.t)
	k.emit("transfer", k.t)
}

func (k *tracker) finish(status, msg string) {
	k.update(func(t *Transfer) { t.Status, t.Error = status, msg })
}

type recvBatch struct {
	tr        *tracker
	saveDir   string
	remaining int
	renames   map[string]string // 顶层名称 -> 实际保存名称（避免覆盖）
	single    bool
	done      chan struct{} // 传输结束（完成、失败或取消）时关闭
}

type Core struct {
	emit   func(string, any)
	onText func(fromID, from, text string)

	cfgMu   sync.Mutex
	cfg     Config
	cfgPath string

	port int
	srv  *http.Server
	disc *Discovery

	mu      sync.Mutex
	pending map[string]chan bool
	batches map[string]*recvBatch
	ended   map[string]endedBatch // 最近结束的接收批次，供发送方查询结束原因
	cancels map[string]context.CancelFunc

	verifySem  chan struct{}        // 限制同时进行的身份核实
	verifyFail map[string]time.Time // 最近核实失败的 IP|ID
}

type endedBatch struct {
	status string
	at     time.Time
}

func newID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func defaultName() string {
	h, _ := os.Hostname()
	h = strings.TrimSuffix(h, ".local")
	if h == "" {
		h = "我的电脑"
	}
	return h
}

func NewCore(cfgDir string, httpPort, discPort int, emit func(string, any), onText func(fromID, from, text string)) (*Core, error) {
	c := &Core{
		emit:    emit,
		onText:  onText,
		pending: map[string]chan bool{},
		batches: map[string]*recvBatch{},
		ended:   map[string]endedBatch{},
		cancels: map[string]context.CancelFunc{},

		verifySem:  make(chan struct{}, 4),
		verifyFail: map[string]time.Time{},
	}
	c.loadConfig(cfgDir)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/ping", c.handlePing)
	mux.HandleFunc("/api/text", c.handleText)
	mux.HandleFunc("/api/offer", c.handleOffer)
	mux.HandleFunc("/api/file", c.handleFile)
	mux.HandleFunc("/api/cancel", c.handleCancel)
	mux.HandleFunc("/api/status", c.handleStatus)

	ln, err := net.Listen("tcp4", fmt.Sprintf(":%d", httpPort))
	if err != nil {
		ln, err = net.Listen("tcp4", ":0")
		if err != nil {
			return nil, err
		}
	}
	c.port = ln.Addr().(*net.TCPAddr).Port
	c.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}

	// 先准备好设备发现，再开始接受请求：处理请求时会用到 c.disc
	c.disc, err = NewDiscovery(discPort, c.selfPacket, func() { emit("peers", c.disc.List()) })
	if err != nil {
		ln.Close()
		return nil, err
	}
	c.disc.Start()
	go c.srv.Serve(ln)
	return c, nil
}

func (c *Core) Close() {
	c.disc.Close()
	c.srv.Close()
}

// ---------- 配置 ----------

func (c *Core) loadConfig(dir string) {
	c.cfgPath = filepath.Join(dir, "config.json")
	home, _ := os.UserHomeDir()
	cfg := Config{AutoCopy: true, Notify: true}
	if b, err := os.ReadFile(c.cfgPath); err == nil {
		json.Unmarshal(b, &cfg)
	}
	if cfg.ID == "" {
		cfg.ID = newID()
	}
	if cfg.Name == "" {
		cfg.Name = defaultName()
	}
	if cfg.SaveDir == "" {
		cfg.SaveDir = filepath.Join(home, "Downloads", "LanBeam")
	}
	c.cfg = cfg
	c.saveConfig()
}

func (c *Core) saveConfig() {
	os.MkdirAll(filepath.Dir(c.cfgPath), 0o755)
	b, _ := json.MarshalIndent(c.cfg, "", "  ")
	os.WriteFile(c.cfgPath, b, 0o644)
}

func (c *Core) Config() Config {
	c.cfgMu.Lock()
	defer c.cfgMu.Unlock()
	return c.cfg
}

func (c *Core) SetConfig(n Config) Config {
	c.cfgMu.Lock()
	nameChanged := false
	if name := strings.TrimSpace(n.Name); name != "" && name != c.cfg.Name {
		c.cfg.Name, nameChanged = name, true
	}
	if n.SaveDir != "" {
		c.cfg.SaveDir = n.SaveDir
	}
	c.cfg.AutoCopy = n.AutoCopy
	c.cfg.ConfirmFiles = n.ConfirmFiles
	c.cfg.Notify = n.Notify
	c.saveConfig()
	out := c.cfg
	c.cfgMu.Unlock()
	if nameChanged {
		c.disc.Announce()
	}
	return out
}

func (c *Core) selfPacket() packet {
	cfg := c.Config()
	return packet{ID: cfg.ID, Name: cfg.Name, OS: goruntime.GOOS, Port: c.port}
}

// ---------- 接收端 ----------

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func errJSON(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func (c *Core) handlePing(w http.ResponseWriter, r *http.Request) {
	pk := c.selfPacket()
	pk.IPs = localIPs()
	writeJSON(w, 200, pk)
}

func (c *Core) handleText(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || fromBrowser(r, "application/json") {
		errJSON(w, 403, "forbidden")
		return
	}
	var m struct {
		sender
		Text string `json:"text"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 20<<20)).Decode(&m); err != nil || m.Text == "" {
		errJSON(w, 400, "bad request")
		return
	}
	id, name, learn := c.verifySender(r, m.sender)
	learn()
	c.onText(id, name, m.Text)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

type offerFile struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// sender 是请求里附带的发送方身份，接收方据此识别设备并能回传。
type sender struct {
	FromID   string `json:"fromId"`
	FromName string `json:"fromName"`
	FromOS   string `json:"fromOs"`
	FromPort int    `json:"fromPort"`
}

func (c *Core) me() sender {
	cfg := c.Config()
	return sender{FromID: cfg.ID, FromName: cfg.Name, FromOS: goruntime.GOOS, FromPort: c.port}
}

// 主动联系我们而被“学到”的设备，以独立的 ID 命名空间记录：它的身份只由它自己声称，
// 不能并入通过广播或手动添加认识的同 ID 设备（否则任何人都能冒充一台离线设备）。
const learnedPrefix = "learned:"

func (c *Core) fail(key string) {
	c.mu.Lock()
	if len(c.verifyFail) > 1000 {
		c.verifyFail = map[string]time.Time{}
	}
	c.verifyFail[key] = time.Now()
	c.mu.Unlock()
}

func (c *Core) recentlyFailed(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	at, ok := c.verifyFail[key]
	return ok && time.Since(at) < 30*time.Second
}

// verifySender 判断请求的发送方。返回会话用的设备 ID（无法确认时为空）、显示名称，
// 以及一个 learn 函数（接受内容后调用，把陌生设备加入列表以便回传）。
//   - 通过广播 / 手动添加认识的 ID：请求必须来自它记录的地址（或经该地址确认的另一块网卡），否则视为未验证；
//   - 其它：回连对方声称的端口确认它在运行 LanBeam，然后记为 learned:ID，与可信设备分开。
func (c *Core) verifySender(r *http.Request, s sender) (id, name string, learn func()) {
	learn = func() {}
	name = cleanPeer(Peer{Name: s.FromName}).Name
	unverified := func() (string, string, func()) { return "", name + "（未验证）", learn }
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !validID(s.FromID) || s.FromID == c.Config().ID {
		return unverified()
	}
	if p, ok := c.disc.Get(s.FromID); ok {
		if p.IP == host || c.peerOwnsIP(p, host) {
			return s.FromID, name, learn
		}
		return unverified()
	}
	lid := learnedPrefix + s.FromID
	if p, ok := c.disc.Get(lid); ok && p.IP == host {
		c.disc.Touch(lid, host)
		return lid, name, learn
	}
	key := "new|" + host + "|" + s.FromID
	if s.FromPort <= 0 || s.FromPort > 65535 || c.recentlyFailed(key) {
		return unverified()
	}
	select {
	case c.verifySem <- struct{}{}:
	default: // 同时核实的请求太多，按未验证处理
		return unverified()
	}
	pk, err := ping(host, s.FromPort)
	<-c.verifySem
	if err != nil || pk.ID != s.FromID {
		c.fail(key)
		return unverified()
	}
	learn = func() { c.disc.Learn(Peer{ID: lid, Name: pk.Name, OS: pk.OS, IP: host, Port: pk.Port}) }
	return lid, name, learn
}

// peerOwnsIP 询问可信地址上的设备：host 是否也是它的地址（多网卡时请求可能从另一个地址发出）。
// 冒充者无法替可信地址回答；回环地址不接受，避免本机任意程序冒充。
func (c *Core) peerOwnsIP(p Peer, host string) bool {
	if ip := net.ParseIP(host); ip == nil || ip.IsLoopback() {
		return false
	}
	key := "own|" + host + "|" + p.ID
	if c.recentlyFailed(key) {
		return false
	}
	select {
	case c.verifySem <- struct{}{}:
	default:
		return false
	}
	pk, err := ping(p.IP, p.Port)
	<-c.verifySem
	if err == nil && pk.ID == p.ID {
		for _, ip := range pk.IPs {
			if ip == host {
				return true
			}
		}
	}
	c.fail(key)
	return false
}

// validID：设备 ID 由 newID 生成（十六进制），只接受字母数字，拒绝 __proto__ 之类的特殊键。
func validID(id string) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return true
}

// fromBrowser 拒绝网页发起的请求（防止任意网页往剪贴板写东西或塞文件）：
// 浏览器跨站请求一定带 Origin；同时要求非“简单请求”的 Content-Type，逼浏览器先做 CORS 预检。
func fromBrowser(r *http.Request, wantType string) bool {
	if r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" {
		return true
	}
	return wantType != "" && !strings.HasPrefix(r.Header.Get("Content-Type"), wantType)
}

func ping(host string, port int) (packet, error) {
	cl := &http.Client{Timeout: 3 * time.Second}
	resp, err := cl.Get(peerURL(Peer{IP: host, Port: port}, "/api/ping"))
	if err != nil {
		return packet{}, err
	}
	defer resp.Body.Close()
	var pk packet
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&pk); err != nil || pk.ID == "" {
		return packet{}, errors.New("not lanbeam")
	}
	return pk, nil
}

type offerReq struct {
	sender
	Title string      `json:"title"`
	Files []offerFile `json:"files"`
}

func (c *Core) handleOffer(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || fromBrowser(r, "application/json") {
		errJSON(w, 403, "forbidden")
		return
	}
	var o offerReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 32<<20)).Decode(&o); err != nil || len(o.Files) == 0 {
		errJSON(w, 400, "bad request")
		return
	}
	var total int64
	for _, f := range o.Files {
		total += f.Size
	}
	fromID, fromName, learn := c.verifySender(r, o.sender)
	cfg := c.Config()

	if cfg.ConfirmFiles {
		reqID := newID()
		ch := make(chan bool, 1)
		c.mu.Lock()
		c.pending[reqID] = ch
		c.mu.Unlock()
		names := []string{}
		for i, f := range o.Files {
			if i >= 5 {
				break
			}
			names = append(names, f.Name)
		}
		c.emit("offer", map[string]any{"reqId": reqID, "fromId": fromID, "from": fromName, "title": o.Title, "count": len(o.Files), "size": total, "names": names})
		accepted := false
		select {
		case accepted = <-ch:
		case <-time.After(60 * time.Second):
		case <-r.Context().Done():
		}
		c.mu.Lock()
		delete(c.pending, reqID)
		c.mu.Unlock()
		c.emit("offer-closed", reqID)
		if !accepted {
			errJSON(w, 403, "对方拒绝了接收")
			return
		}
	}
	learn() // 接受之后才把对方加入设备列表

	if err := os.MkdirAll(cfg.SaveDir, 0o755); err != nil {
		errJSON(w, 500, "对方无法创建保存目录")
		return
	}
	b := &recvBatch{saveDir: cfg.SaveDir, remaining: len(o.Files), renames: map[string]string{}, single: len(o.Files) == 1, done: make(chan struct{})}
	for _, f := range o.Files {
		rel, ok := safeRel(f.Name)
		if !ok {
			errJSON(w, 400, "非法文件名")
			return
		}
		top := strings.SplitN(filepath.ToSlash(rel), "/", 2)[0]
		if _, done := b.renames[top]; !done {
			b.renames[top] = filepath.Base(uniquePath(filepath.Join(cfg.SaveDir, top)))
		}
	}
	token := newID()
	b.tr = newTracker(Transfer{
		ID: token, Dir: "recv", PeerID: fromID, Peer: fromName, Title: o.Title,
		Count: len(o.Files), Size: total, Status: "running", Path: cfg.SaveDir,
	}, c.emit)
	c.mu.Lock()
	c.batches[token] = b
	c.mu.Unlock()
	writeJSON(w, 200, map[string]string{"token": token})
}

func (c *Core) RespondOffer(reqID string, accept bool) {
	c.mu.Lock()
	ch := c.pending[reqID]
	c.mu.Unlock()
	if ch != nil {
		select {
		case ch <- accept:
		default:
		}
	}
}

func (c *Core) endBatch(token, status, msg string) {
	c.mu.Lock()
	b := c.batches[token]
	delete(c.batches, token)
	if b != nil {
		for k, e := range c.ended {
			if time.Since(e.at) > 30*time.Minute {
				delete(c.ended, k)
			}
		}
		c.ended[token] = endedBatch{status, time.Now()}
	}
	c.mu.Unlock()
	if b != nil {
		close(b.done)
		b.tr.finish(status, msg)
	}
}

func (c *Core) handleFile(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	token := q.Get("token")
	c.mu.Lock()
	b := c.batches[token]
	c.mu.Unlock()
	if r.Method != http.MethodPost || fromBrowser(r, "application/octet-stream") {
		errJSON(w, 403, "forbidden")
		return
	}
	if b == nil {
		errJSON(w, 403, "传输已取消或已失效")
		return
	}
	rel, ok := safeRel(q.Get("name"))
	if !ok {
		errJSON(w, 400, "非法文件名")
		return
	}
	parts := strings.SplitN(filepath.ToSlash(rel), "/", 2)
	if nn, ok := b.renames[parts[0]]; ok {
		parts[0] = nn
	}
	dest := filepath.Join(b.saveDir, filepath.FromSlash(strings.Join(parts, "/")))
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		c.endBatch(token, "error", "无法创建目录")
		errJSON(w, 500, "无法创建目录")
		return
	}
	dest = uniquePath(dest)
	tmp := dest + ".lbtmp"
	f, err := os.Create(tmp)
	if err != nil {
		c.endBatch(token, "error", "无法写入文件")
		errJSON(w, 500, "无法写入文件")
		return
	}
	// 读超时：对方 60 秒没有数据就放弃；接收方取消时立即让阻塞的读返回
	rc := http.NewResponseController(w)
	rc.SetReadDeadline(time.Now().Add(idleTimeout))
	stop, exited := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(exited)
		select {
		case <-b.done:
			rc.SetReadDeadline(time.Now())
		case <-stop:
		}
	}()
	var extended time.Time
	n, err := io.Copy(f, &countReader{r: r.Body, done: b.done, add: func(k int64) {
		b.tr.add(k)
		if now := time.Now(); now.Sub(extended) > 5*time.Second {
			extended = now
			rc.SetReadDeadline(now.Add(idleTimeout))
		}
	}})
	close(stop)
	<-exited // 处理函数返回后不能再碰 ResponseController
	f.Close()
	select {
	case <-b.done:
		err = errCanceled
	default:
	}
	if err == nil && r.ContentLength >= 0 && n != r.ContentLength {
		err = io.ErrUnexpectedEOF
	}
	left := 0
	if err == nil {
		// 与 endBatch 互斥：确认批次仍有效再落盘，避免取消后仍留下文件
		c.mu.Lock()
		if c.batches[token] != b {
			err = errCanceled
		} else if err = os.Rename(tmp, dest); err == nil {
			markDownloaded(dest)
			b.remaining--
			left = b.remaining
		}
		c.mu.Unlock()
	}
	if err != nil {
		os.Remove(tmp)
		if errors.Is(err, errCanceled) {
			errJSON(w, 409, "对方已取消")
			return
		}
		c.endBatch(token, "error", "传输中断")
		errJSON(w, 500, "传输中断")
		return
	}
	if b.single {
		b.tr.update(func(t *Transfer) { t.Path = dest })
	} else if len(b.renames) == 1 {
		for _, v := range b.renames {
			p := filepath.Join(b.saveDir, v)
			b.tr.update(func(t *Transfer) { t.Path = p })
		}
	}
	if left <= 0 {
		c.endBatch(token, "done", "")
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (c *Core) handleStatus(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("token")
	c.mu.Lock()
	status := "unknown"
	if _, ok := c.batches[token]; ok {
		status = "running"
	} else if e, ok := c.ended[token]; ok {
		status = e.status
	}
	c.mu.Unlock()
	writeJSON(w, 200, map[string]string{"status": status})
}

func (c *Core) handleCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || fromBrowser(r, "") {
		errJSON(w, 403, "forbidden")
		return
	}
	c.endBatch(r.URL.Query().Get("token"), "canceled", "对方已取消")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

var errCanceled = errors.New("canceled")

const idleTimeout = 60 * time.Second

type countReader struct {
	r    io.Reader
	add  func(int64)
	done <-chan struct{}
}

func (c *countReader) Read(p []byte) (int, error) {
	if c.done != nil {
		select {
		case <-c.done:
			return 0, errCanceled
		default:
		}
	}
	n, err := c.r.Read(p)
	if n > 0 {
		c.add(int64(n))
	}
	return n, err
}

var winReserved = map[string]bool{"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "LPT1": true, "LPT2": true, "LPT3": true}

// safeRel 把对方给的相对路径清洗成安全的本地相对路径，禁止跳出保存目录。
func safeRel(name string) (string, bool) {
	name = strings.ReplaceAll(name, "\\", "/")
	var out []string
	for _, p := range strings.Split(name, "/") {
		p = strings.TrimSpace(p)
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			return "", false
		}
		p = strings.Map(func(r rune) rune {
			if r < 32 || strings.ContainsRune(`<>:"|?*`, r) {
				return '_'
			}
			return r
		}, p)
		p = strings.TrimRight(p, ". ")
		if p == "" {
			p = "_"
		}
		if winReserved[strings.ToUpper(strings.SplitN(p, ".", 2)[0])] {
			p = "_" + p
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return "", false
	}
	return filepath.Join(out...), true
}

func uniquePath(p string) string {
	if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
		return p
	}
	dir, base := filepath.Split(p)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	for i := 1; ; i++ {
		c := filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if _, err := os.Lstat(c); errors.Is(err, fs.ErrNotExist) {
			return c
		}
	}
}

// ---------- 发送端 ----------

var (
	quickClient  = &http.Client{Timeout: 20 * time.Second}
	offerClient  = &http.Client{Timeout: 90 * time.Second}
	uploadClient = &http.Client{Transport: &http.Transport{
		DialContext:     (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		WriteBufferSize: 256 << 10,
		ReadBufferSize:  64 << 10,
	}}
)

func peerURL(p Peer, path string) string {
	return "http://" + net.JoinHostPort(p.IP, strconv.Itoa(p.Port)) + path
}

func respErr(resp *http.Response) error {
	var m struct {
		Error string `json:"error"`
	}
	json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&m)
	if m.Error == "" {
		m.Error = resp.Status
	}
	return errors.New(m.Error)
}

func (c *Core) peer(id string) (Peer, error) {
	p, ok := c.disc.Get(id)
	if !ok {
		return p, errors.New("设备已离线")
	}
	return p, nil
}

func (c *Core) Peers() []Peer { return c.disc.List() }

func (c *Core) SendText(peerID, text string) error {
	p, err := c.peer(peerID)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(struct {
		sender
		Text string `json:"text"`
	}{c.me(), text})
	resp, err := quickClient.Post(peerURL(p, "/api/text"), "application/json", bytes.NewReader(body))
	if err != nil {
		return errors.New("无法连接到对方：" + err.Error())
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return respErr(resp)
	}
	return nil
}

type outFile struct {
	path string
	rel  string
	size int64
}

func collectFiles(paths []string) ([]outFile, string, error) {
	var files []outFile
	for _, root := range paths {
		st, err := os.Stat(root)
		if err != nil {
			return nil, "", err
		}
		base := filepath.Base(root)
		if !st.IsDir() {
			files = append(files, outFile{root, base, st.Size()})
			continue
		}
		err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			files = append(files, outFile{p, filepath.ToSlash(filepath.Join(base, rel)), info.Size()})
			return nil
		})
		if err != nil {
			return nil, "", err
		}
	}
	if len(files) == 0 {
		return nil, "", errors.New("没有可发送的文件")
	}
	title := filepath.Base(paths[0])
	if len(paths) > 1 {
		title += fmt.Sprintf(" 等 %d 项", len(paths))
	}
	return files, title, nil
}

func (c *Core) SendPaths(peerID string, paths []string) (string, error) {
	p, err := c.peer(peerID)
	if err != nil {
		return "", err
	}
	files, title, err := collectFiles(paths)
	if err != nil {
		return "", err
	}
	var total int64
	offer := offerReq{sender: c.me(), Title: title}
	for _, f := range files {
		total += f.size
		offer.Files = append(offer.Files, offerFile{f.rel, f.size})
	}
	id := newID()
	ctx, cancel := context.WithCancel(context.Background())
	c.mu.Lock()
	c.cancels[id] = cancel
	c.mu.Unlock()
	tr := newTracker(Transfer{ID: id, Dir: "send", PeerID: p.ID, Peer: p.Name, Title: title, Count: len(files), Size: total, Status: "waiting"}, c.emit)

	go func() {
		defer func() {
			c.mu.Lock()
			delete(c.cancels, id)
			c.mu.Unlock()
			cancel()
		}()
		token, err := c.sendOffer(ctx, p, offer)
		if err != nil {
			if ctx.Err() != nil {
				tr.finish("canceled", "已取消")
			} else if strings.Contains(err.Error(), "拒绝") {
				tr.finish("rejected", err.Error())
			} else {
				tr.finish("error", err.Error())
			}
			return
		}
		tr.update(func(t *Transfer) { t.Status = "running" })
		for _, f := range files {
			if err := c.upload(ctx, p, token, f, tr); err != nil {
				if ctx.Err() != nil {
					go quickClient.Post(peerURL(p, "/api/cancel?token="+token), "", nil)
					tr.finish("canceled", "已取消")
				} else if msg := err.Error(); msg == "对方已取消" || msg == "传输已取消或已失效" {
					tr.finish("canceled", "对方已取消")
				} else {
					tr.finish("error", msg)
				}
				return
			}
		}
		tr.finish("done", "")
	}()
	return id, nil
}

func (c *Core) sendOffer(ctx context.Context, p Peer, offer offerReq) (string, error) {
	body, _ := json.Marshal(offer)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, peerURL(p, "/api/offer"), strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := offerClient.Do(req)
	if err != nil {
		return "", errors.New("无法连接到对方")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", respErr(resp)
	}
	var m struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil || m.Token == "" {
		return "", errors.New("对方响应异常")
	}
	return m.Token, nil
}

func (c *Core) upload(ctx context.Context, p Peer, token string, f outFile, tr *tracker) error {
	fh, err := os.Open(f.path)
	if err != nil {
		return fmt.Errorf("无法读取 %s", f.rel)
	}
	defer fh.Close()
	u := peerURL(p, "/api/file?token="+url.QueryEscape(token)+"&name="+url.QueryEscape(f.rel))
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, u, &countReader{r: fh, add: tr.add})
	req.ContentLength = f.size
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := uploadClient.Do(req)
	if err != nil {
		// 接收方取消时会直接断开连接，发送方可能读不到 409，这里再问一次原因
		if ctx.Err() == nil && c.remoteStatus(p, token) == "canceled" {
			return errors.New("对方已取消")
		}
		return errors.New("传输中断")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return respErr(resp)
	}
	return nil
}

// Cancel 取消一个传输：发送中的直接中止；接收中的标记为已取消，正在写入的文件会被丢弃。
func (c *Core) remoteStatus(p Peer, token string) string {
	cl := &http.Client{Timeout: 3 * time.Second}
	resp, err := cl.Get(peerURL(p, "/api/status?token="+url.QueryEscape(token)))
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var m struct {
		Status string `json:"status"`
	}
	json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&m)
	return m.Status
}

func (c *Core) Cancel(id string) {
	c.mu.Lock()
	cancel := c.cancels[id]
	_, recv := c.batches[id]
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if recv {
		c.endBatch(id, "canceled", "已取消")
	}
}

func (c *Core) AddPeer(addr string) (Peer, error) {
	addr = strings.TrimSpace(addr)
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		host, portStr = addr, strconv.Itoa(defaultHTTPPort)
	}
	port, _ := strconv.Atoi(portStr)
	pk, err := ping(host, port)
	if err != nil {
		return Peer{}, errors.New("连接失败，请确认对方已打开 LanBeam 且 IP 正确")
	}
	if pk.ID == c.Config().ID {
		return Peer{}, errors.New("这是本机")
	}
	if !validID(pk.ID) {
		return Peer{}, errors.New("对方不是 LanBeam")
	}
	p := Peer{ID: pk.ID, Name: pk.Name, OS: pk.OS, IP: host, Port: pk.Port}
	c.disc.AddManual(p)
	return p, nil
}

func (c *Core) RemovePeer(id string) { c.disc.remove(id, true) }
