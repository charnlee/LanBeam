package main

import (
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
}

type Transfer struct {
	ID     string `json:"id"`
	Dir    string `json:"dir"` // send | recv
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

func (k *tracker) add(n int64) {
	k.mu.Lock()
	k.t.Done += n
	var snap *Transfer
	if now := time.Now(); now.Sub(k.last) > 200*time.Millisecond {
		k.last = now
		s := k.t
		snap = &s
	}
	k.mu.Unlock()
	if snap != nil {
		k.emit("transfer", *snap)
	}
}

func (k *tracker) update(f func(t *Transfer)) {
	k.mu.Lock()
	f(&k.t)
	s := k.t
	k.mu.Unlock()
	k.emit("transfer", s)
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
}

type Core struct {
	emit   func(string, any)
	onText func(from, text string)

	cfgMu   sync.Mutex
	cfg     Config
	cfgPath string

	port int
	srv  *http.Server
	disc *Discovery

	mu      sync.Mutex
	pending map[string]chan bool
	batches map[string]*recvBatch
	cancels map[string]context.CancelFunc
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

func NewCore(cfgDir string, httpPort, discPort int, emit func(string, any), onText func(from, text string)) (*Core, error) {
	c := &Core{
		emit:    emit,
		onText:  onText,
		pending: map[string]chan bool{},
		batches: map[string]*recvBatch{},
		cancels: map[string]context.CancelFunc{},
	}
	c.loadConfig(cfgDir)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/ping", c.handlePing)
	mux.HandleFunc("/api/text", c.handleText)
	mux.HandleFunc("/api/offer", c.handleOffer)
	mux.HandleFunc("/api/file", c.handleFile)
	mux.HandleFunc("/api/cancel", c.handleCancel)

	ln, err := net.Listen("tcp4", fmt.Sprintf(":%d", httpPort))
	if err != nil {
		ln, err = net.Listen("tcp4", ":0")
		if err != nil {
			return nil, err
		}
	}
	c.port = ln.Addr().(*net.TCPAddr).Port
	c.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go c.srv.Serve(ln)

	c.disc, err = NewDiscovery(discPort, c.selfPacket, func() { emit("peers", c.disc.List()) })
	if err != nil {
		c.srv.Close()
		return nil, err
	}
	c.disc.Start()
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
	cfg := Config{AutoCopy: true}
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
	writeJSON(w, 200, c.selfPacket())
}

func (c *Core) handleText(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		errJSON(w, 405, "method")
		return
	}
	var m struct {
		FromName string `json:"fromName"`
		Text     string `json:"text"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 20<<20)).Decode(&m); err != nil || m.Text == "" {
		errJSON(w, 400, "bad request")
		return
	}
	c.onText(m.FromName, m.Text)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

type offerFile struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

type offerReq struct {
	FromName string      `json:"fromName"`
	Title    string      `json:"title"`
	Files    []offerFile `json:"files"`
}

func (c *Core) handleOffer(w http.ResponseWriter, r *http.Request) {
	var o offerReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 32<<20)).Decode(&o); err != nil || len(o.Files) == 0 {
		errJSON(w, 400, "bad request")
		return
	}
	var total int64
	for _, f := range o.Files {
		total += f.Size
	}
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
		c.emit("offer", map[string]any{"reqId": reqID, "from": o.FromName, "title": o.Title, "count": len(o.Files), "size": total, "names": names})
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

	if err := os.MkdirAll(cfg.SaveDir, 0o755); err != nil {
		errJSON(w, 500, "对方无法创建保存目录")
		return
	}
	b := &recvBatch{saveDir: cfg.SaveDir, remaining: len(o.Files), renames: map[string]string{}, single: len(o.Files) == 1}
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
		ID: token, Dir: "recv", Peer: o.FromName, Title: o.Title,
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
	c.mu.Unlock()
	if b != nil {
		b.tr.finish(status, msg)
	}
}

func (c *Core) handleFile(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	token := q.Get("token")
	c.mu.Lock()
	b := c.batches[token]
	c.mu.Unlock()
	if b == nil || r.Method != http.MethodPost {
		errJSON(w, 403, "无效的传输")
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
	n, err := io.Copy(f, &countReader{r: r.Body, add: b.tr.add})
	f.Close()
	if err == nil && r.ContentLength >= 0 && n != r.ContentLength {
		err = io.ErrUnexpectedEOF
	}
	if err == nil {
		err = os.Rename(tmp, dest)
	}
	if err != nil {
		os.Remove(tmp)
		c.endBatch(token, "error", "传输中断")
		errJSON(w, 500, "传输中断")
		return
	}
	c.mu.Lock()
	b.remaining--
	left := b.remaining
	c.mu.Unlock()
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

func (c *Core) handleCancel(w http.ResponseWriter, r *http.Request) {
	c.endBatch(r.URL.Query().Get("token"), "canceled", "对方已取消")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

type countReader struct {
	r   io.Reader
	add func(int64)
}

func (c *countReader) Read(p []byte) (int, error) {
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
	body, _ := json.Marshal(map[string]string{"fromName": c.Config().Name, "text": text})
	resp, err := quickClient.Post(peerURL(p, "/api/text"), "application/json", strings.NewReader(string(body)))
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
	offer := offerReq{FromName: c.Config().Name, Title: title}
	for _, f := range files {
		total += f.size
		offer.Files = append(offer.Files, offerFile{f.rel, f.size})
	}
	id := newID()
	ctx, cancel := context.WithCancel(context.Background())
	c.mu.Lock()
	c.cancels[id] = cancel
	c.mu.Unlock()
	tr := newTracker(Transfer{ID: id, Dir: "send", Peer: p.Name, Title: title, Count: len(files), Size: total, Status: "waiting"}, c.emit)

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
				} else {
					tr.finish("error", err.Error())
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
		return errors.New("传输中断")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return respErr(resp)
	}
	return nil
}

func (c *Core) Cancel(id string) {
	c.mu.Lock()
	cancel := c.cancels[id]
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (c *Core) AddPeer(addr string) (Peer, error) {
	addr = strings.TrimSpace(addr)
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		host, portStr = addr, strconv.Itoa(defaultHTTPPort)
	}
	port, _ := strconv.Atoi(portStr)
	tmp := Peer{IP: host, Port: port}
	cl := &http.Client{Timeout: 3 * time.Second}
	resp, err := cl.Get(peerURL(tmp, "/api/ping"))
	if err != nil {
		return Peer{}, errors.New("连接失败，请确认对方已打开 LanBeam且 IP 正确")
	}
	defer resp.Body.Close()
	var pk packet
	if json.NewDecoder(resp.Body).Decode(&pk) != nil || pk.ID == "" {
		return Peer{}, errors.New("对方不是 LanBeam")
	}
	if pk.ID == c.Config().ID {
		return Peer{}, errors.New("这是本机")
	}
	p := Peer{ID: pk.ID, Name: pk.Name, OS: pk.OS, IP: host, Port: pk.Port}
	c.disc.AddManual(p)
	return p, nil
}

func (c *Core) RemovePeer(id string) { c.disc.remove(id, true) }
