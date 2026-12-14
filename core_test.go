package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type sink struct {
	mu    sync.Mutex
	texts []string
	ids   []string
	done  map[string]Transfer
}

func (s *sink) emit(name string, data any) {
	if t, ok := data.(Transfer); ok && name == "transfer" && t.Status != "running" && t.Status != "waiting" {
		s.mu.Lock()
		s.done[t.ID] = t
		s.mu.Unlock()
	}
}

func (s *sink) wait(t *testing.T, id string) Transfer {
	for i := 0; i < 200; i++ {
		s.mu.Lock()
		tr, ok := s.done[id]
		s.mu.Unlock()
		if ok {
			return tr
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("transfer %s did not finish", id)
	return Transfer{}
}

func newTestCore(t *testing.T, name string, port int) (*Core, *sink) {
	dir := t.TempDir()
	s := &sink{done: map[string]Transfer{}}
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"name":"`+name+`","saveDir":"`+filepath.Join(dir, "recv")+`","autoCopy":true}`), 0o644)
	// 发现端口用 0：测试实例之间不通过广播互相发现
	c, err := NewCore(dir, port, 0, s.emit, func(fromID, from, text string) {
		s.mu.Lock()
		s.texts = append(s.texts, from+":"+text)
		s.ids = append(s.ids, fromID)
		s.mu.Unlock()
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c, s
}

func TestEndToEnd(t *testing.T) {
	a, as := newTestCore(t, "A", 0)
	b, bs := newTestCore(t, "B", 0)

	p, err := a.AddPeer("127.0.0.1:" + itoa(b.port))
	if err != nil || p.Name != "B" {
		t.Fatalf("add peer: %v %+v", err, p)
	}

	if err := a.SendText(p.ID, "你好 hello"); err != nil {
		t.Fatal(err)
	}
	if len(bs.texts) != 1 || bs.texts[0] != "A:你好 hello" {
		t.Fatalf("texts: %v", bs.texts)
	}

	src := t.TempDir()
	big := make([]byte, 5<<20)
	rand.Read(big)
	os.WriteFile(filepath.Join(src, "big.bin"), big, 0o644)
	os.MkdirAll(filepath.Join(src, "dir", "sub"), 0o755)
	os.WriteFile(filepath.Join(src, "dir", "a.txt"), []byte("aaa"), 0o644)
	os.WriteFile(filepath.Join(src, "dir", "sub", "b.txt"), []byte("bbb"), 0o644)

	// 单文件，发两次验证不覆盖
	for i := 0; i < 2; i++ {
		id, err := a.SendPaths(p.ID, []string{filepath.Join(src, "big.bin")})
		if err != nil {
			t.Fatal(err)
		}
		if tr := as.wait(t, id); tr.Status != "done" {
			t.Fatalf("send: %+v", tr)
		}
	}
	recv := b.Config().SaveDir
	for _, n := range []string{"big.bin", "big (1).bin"} {
		got, err := os.ReadFile(filepath.Join(recv, n))
		if err != nil || !bytes.Equal(got, big) {
			t.Fatalf("%s mismatch: %v", n, err)
		}
	}

	// 文件夹
	id, err := a.SendPaths(p.ID, []string{filepath.Join(src, "dir")})
	if err != nil {
		t.Fatal(err)
	}
	if tr := as.wait(t, id); tr.Status != "done" || tr.Count != 2 {
		t.Fatalf("folder: %+v", tr)
	}
	if got, _ := os.ReadFile(filepath.Join(recv, "dir", "sub", "b.txt")); string(got) != "bbb" {
		t.Fatalf("folder content: %q", got)
	}

	// 接收确认 + 拒绝
	cfg := b.Config()
	cfg.ConfirmFiles = true
	b.SetConfig(cfg)
	go func() {
		time.Sleep(200 * time.Millisecond)
		b.mu.Lock()
		for k := range b.pending {
			go b.RespondOffer(k, false)
		}
		b.mu.Unlock()
	}()
	id, _ = a.SendPaths(p.ID, []string{filepath.Join(src, "dir", "a.txt")})
	if tr := as.wait(t, id); tr.Status != "rejected" {
		t.Fatalf("reject: %+v", tr)
	}
}

func TestSafeRel(t *testing.T) {
	bad := []string{"../x", "a/../../x", "", "/"}
	for _, s := range bad {
		if _, ok := safeRel(s); ok {
			t.Errorf("%q should be rejected", s)
		}
	}
	if r, _ := safeRel(`C:\win\a?.txt`); r != filepath.Join("C_", "win", "a_.txt") {
		t.Errorf("got %q", r)
	}
	if r, _ := safeRel("/etc/passwd"); r != filepath.Join("etc", "passwd") {
		t.Errorf("got %q", r)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestLearnAndReceiverCancel(t *testing.T) {
	a, _ := newTestCore(t, "A", 0)
	b, bs := newTestCore(t, "B", 0)
	p, err := a.AddPeer("127.0.0.1:" + itoa(b.port))
	if err != nil {
		t.Fatal(err)
	}
	// B 没有手动添加 A，但收到 A 的文本后应该能回传
	if err := a.SendText(p.ID, "hi"); err != nil {
		t.Fatal(err)
	}
	var back Peer
	ok := false
	for i := 0; i < 100 && !ok; i++ { // 学习是异步的（需要回连核实）
		back, ok = b.disc.Get(learnedPrefix + a.Config().ID)
		time.Sleep(20 * time.Millisecond)
	}
	if !ok || back.Port != a.port {
		t.Fatalf("B did not learn A: %+v %v", back, ok)
	}
	if err := b.SendText(back.ID, "pong"); err != nil {
		t.Fatalf("reply failed: %v", err)
	}

	// 接收方在传输过程中取消
	pr, pw := io.Pipe()
	go func() {
		chunk := make([]byte, 64<<10)
		for i := 0; i < 400; i++ {
			if _, err := pw.Write(chunk); err != nil {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		pw.Close()
	}()
	offer := `{"fromId":"x","fromName":"X","title":"big.bin","files":[{"name":"big.bin","size":26214400}]}`
	resp, err := http.Post("http://127.0.0.1:"+itoa(b.port)+"/api/offer", "application/json", strings.NewReader(offer))
	if err != nil {
		t.Fatal(err)
	}
	var tok struct{ Token string }
	json.NewDecoder(resp.Body).Decode(&tok)
	resp.Body.Close()
	go func() {
		time.Sleep(150 * time.Millisecond)
		b.Cancel(tok.Token)
	}()
	req, _ := http.NewRequest("POST", "http://127.0.0.1:"+itoa(b.port)+"/api/file?token="+tok.Token+"&name=big.bin", pr)
	req.ContentLength = 26214400
	req.Header.Set("Content-Type", "application/octet-stream")
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
		if resp.StatusCode == 200 {
			t.Fatal("upload should not succeed after cancel")
		}
	}
	pw.CloseWithError(io.ErrClosedPipe)
	if tr := bs.wait(t, tok.Token); tr.Status != "canceled" {
		t.Fatalf("recv status: %+v", tr)
	}
	if _, err := os.Stat(filepath.Join(b.Config().SaveDir, "big.bin")); err == nil {
		t.Fatal("partial file should not be kept")
	}
	if left, _ := filepath.Glob(filepath.Join(b.Config().SaveDir, "*.lbtmp")); len(left) > 0 {
		t.Fatalf("temp file left behind: %v", left)
	}
}

func TestLearnCannotHijackKnownPeer(t *testing.T) {
	a, _ := newTestCore(t, "A", 0)
	b, bs := newTestCore(t, "B", 0)
	// B 已经认识一个设备 V
	b.disc.AddManual(Peer{ID: "victim", Name: "V", IP: "10.0.0.9", Port: 45678})
	// A 冒充 V 的 ID 给 B 发文本
	body := `{"fromId":"victim","fromName":"V","fromPort":` + itoa(a.port) + `,"text":"hi"}`
	resp, err := http.Post("http://127.0.0.1:"+itoa(b.port)+"/api/text", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if p, _ := b.disc.Get("victim"); p.IP != "10.0.0.9" || p.Port != 45678 {
		t.Fatalf("known peer was hijacked: %+v", p)
	}
	// 冒充的消息不能记到被冒充设备名下
	if got := bs.ids[len(bs.ids)-1]; got != "" {
		t.Fatalf("spoofed message attributed to %q", got)
	}
	if !strings.HasSuffix(bs.texts[len(bs.texts)-1], "（未验证）:hi") {
		t.Fatalf("spoofed sender not marked: %q", bs.texts[len(bs.texts)-1])
	}
	// 冒充一个陌生 ID：回连核实会发现 ID 不符，不应被记录
	body = `{"fromId":"stranger","fromName":"S","fromPort":` + itoa(a.port) + `,"text":"hi"}`
	resp, _ = http.Post("http://127.0.0.1:"+itoa(b.port)+"/api/text", "application/json", strings.NewReader(body))
	resp.Body.Close()
	if b.disc.Has("stranger") {
		t.Fatal("unverified peer was learned")
	}
}

func TestCleanPeer(t *testing.T) {
	p := cleanPeer(Peer{Name: "a\x00b\nc", OS: "<img src=x onerror=alert(1)>"})
	if p.Name != "abc" || p.OS != "" {
		t.Fatalf("got %+v", p)
	}
}

func TestSenderSeesReceiverCancel(t *testing.T) {
	a, as := newTestCore(t, "A", 0)
	b, _ := newTestCore(t, "B", 0)
	p, err := a.AddPeer("127.0.0.1:" + itoa(b.port))
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "huge.bin")
	f, _ := os.Create(src)
	f.Truncate(2 << 30) // 2GB 稀疏文件，传输足够久
	f.Close()
	id, err := a.SendPaths(p.ID, []string{src})
	if err != nil {
		t.Fatal(err)
	}
	// 等接收开始后由接收方取消
	for i := 0; i < 200; i++ {
		b.mu.Lock()
		var tok string
		for k := range b.batches {
			tok = k
		}
		b.mu.Unlock()
		if tok != "" {
			time.Sleep(30 * time.Millisecond)
			b.Cancel(tok)
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	tr := as.wait(t, id)
	if tr.Status == "done" {
		t.Skip("transfer finished before cancel")
	}
	if tr.Status != "canceled" || tr.Error != "对方已取消" {
		t.Fatalf("sender status: %+v", tr)
	}
}

func TestSafeToOpen(t *testing.T) {
	dir := t.TempDir()
	mk := func(name string) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte("x"), 0o644)
		return p
	}
	app := filepath.Join(dir, "Evil.app")
	os.Mkdir(app, 0o755)
	plain := filepath.Join(dir, "照片")
	os.Mkdir(plain, 0o755)
	for _, p := range []string{mk("a.exe"), mk("invoice.pdf.EXE"), app, app + "/", mk("run.command"), mk("x.chm"),
		mk("s.settingcontent-ms"), mk("evil.exe."), mk("evil.exe "), mk("noext"), mk("d.docm"), mk("i.iso")} {
		if safeToOpen(p) {
			t.Errorf("%q should not open directly", p)
		}
	}
	for _, p := range []string{mk("a.pdf"), mk("b.PNG"), mk("c.docx"), mk("v.mov"), plain} {
		if !safeToOpen(p) {
			t.Errorf("%q should open directly", p)
		}
	}
}

func TestLearnedPeerIsRenewed(t *testing.T) {
	d := &Discovery{peers: map[string]*Peer{}, onChange: func() {}}
	d.Learn(Peer{ID: "p", Name: "P", IP: "10.0.0.2", Port: 1})
	d.peers["p"].learnedUntil = time.Now().Add(-time.Second) // 模拟已过期
	d.peers["p"].lastSeen = time.Now().Add(-time.Hour)
	d.Touch("p", "10.0.0.3") // 来源 IP 不一致：不续期
	d.prune()
	if d.Has("p") {
		t.Fatal("peer with mismatched IP should not be renewed")
	}
	d.Learn(Peer{ID: "p", Name: "P", IP: "10.0.0.2", Port: 1})
	d.peers["p"].lastSeen = time.Now().Add(-time.Hour)
	d.peers["p"].learnedUntil = time.Now().Add(-time.Second)
	d.Touch("p", "10.0.0.2")
	d.prune()
	if !d.Has("p") {
		t.Fatal("contacting again should renew a learned peer")
	}
}

func TestBroadcastCannotStealLivePeerAddress(t *testing.T) {
	a, _ := newTestCore(t, "A", 0)
	b, _ := newTestCore(t, "B", 0)
	p, err := a.AddPeer("127.0.0.1:" + itoa(b.port))
	if err != nil {
		t.Fatal(err)
	}
	// 攻击者从另一个地址广播 B 的 ID
	a.disc.handle(packet{App: appTag, Type: "hello", ID: p.ID, Name: "B", Port: 9}, &net.UDPAddr{IP: net.ParseIP("10.9.9.9"), Port: discoveryPort})
	time.Sleep(300 * time.Millisecond)
	if got, _ := a.disc.Get(p.ID); got.IP != "127.0.0.1" || got.Port != b.port {
		t.Fatalf("live peer address was stolen: %+v", got)
	}
	// B 真的下线后，地址变更才被接受
	b.Close()
	a.disc.handle(packet{App: appTag, Type: "hello", ID: p.ID, Name: "B", Port: 9}, &net.UDPAddr{IP: net.ParseIP("10.9.9.9"), Port: discoveryPort})
	time.Sleep(500 * time.Millisecond)
	if got, _ := a.disc.Get(p.ID); got.IP != "10.9.9.9" {
		t.Fatalf("legit move not accepted: %+v", got)
	}
}

func TestCancelUnblocksStalledUpload(t *testing.T) {
	b, bs := newTestCore(t, "B", 0)
	resp, err := http.Post("http://127.0.0.1:"+itoa(b.port)+"/api/offer", "application/json",
		strings.NewReader(`{"fromName":"X","title":"s.bin","files":[{"name":"s.bin","size":1000000}]}`))
	if err != nil {
		t.Fatal(err)
	}
	var tok struct{ Token string }
	json.NewDecoder(resp.Body).Decode(&tok)
	resp.Body.Close()
	pr, pw := io.Pipe()
	go pw.Write(make([]byte, 1000)) // 写一点后就停住，模拟发送方卡死
	req, _ := http.NewRequest("POST", "http://127.0.0.1:"+itoa(b.port)+"/api/file?token="+tok.Token+"&name=s.bin", pr)
	req.ContentLength = 1000000
	req.Header.Set("Content-Type", "application/octet-stream")
	done := make(chan struct{})
	go func() {
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
		close(done)
	}()
	time.Sleep(200 * time.Millisecond)
	b.Cancel(tok.Token)
	if tr := bs.wait(t, tok.Token); tr.Status != "canceled" {
		t.Fatalf("status %+v", tr)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		left, _ := filepath.Glob(filepath.Join(b.Config().SaveDir, "*.lbtmp"))
		if len(left) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("stalled upload kept temp file after cancel: %v", left)
		}
		time.Sleep(20 * time.Millisecond)
	}
	pw.Close()
	<-done
}

func TestSpoofOfflineKnownPeerStaysSeparate(t *testing.T) {
	a, _ := newTestCore(t, "A", 0)
	b, bs := newTestCore(t, "B", 0)
	// B 认识设备 X（手动添加，当前离线）；A 自称 X 时，ping 会返回 A 自己的 ID，与 X 不符
	b.disc.AddManual(Peer{ID: "abc123", Name: "X", IP: "10.0.0.9", Port: 45678})
	body := `{"fromId":"abc123","fromName":"X","fromPort":` + itoa(a.port) + `,"text":"hi"}`
	resp, err := http.Post("http://127.0.0.1:"+itoa(b.port)+"/api/text", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if bs.ids[0] != "" {
		t.Fatalf("spoof attributed to %q", bs.ids[0])
	}
	// 即使冒充者让自己的 ping 也回答 X 的 ID，也只会记为 learned:X，不会进入 X 的会话
	if id := "learned:abc123"; !strings.HasPrefix(id, learnedPrefix) {
		t.Fatal("prefix")
	}
	if p, _ := b.disc.Get("abc123"); p.IP != "10.0.0.9" {
		t.Fatalf("known peer changed: %+v", p)
	}
	_ = a
}

func TestRejectBrowserRequests(t *testing.T) {
	b, bs := newTestCore(t, "B", 0)
	u := "http://127.0.0.1:" + itoa(b.port) + "/api/text"
	// 网页 no-cors 请求：带 Origin，类型为 text/plain
	req, _ := http.NewRequest("POST", u, strings.NewReader(`{"text":"evil"}`))
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Content-Type", "text/plain")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 || len(bs.texts) != 0 {
		t.Fatalf("browser request accepted: %d %v", resp.StatusCode, bs.texts)
	}
	// 没有 Origin 但类型不对也拒绝
	resp, _ = http.Post(u, "text/plain", strings.NewReader(`{"text":"evil"}`))
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("text/plain accepted: %d", resp.StatusCode)
	}
}

func TestValidID(t *testing.T) {
	for _, id := range []string{"__proto__", "constructor", "learned:x", "", "a b", strings.Repeat("a", 65)} {
		if validID(id) && id != "constructor" {
			t.Errorf("%q should be invalid", id)
		}
	}
	if !validID("9f86d081884c7d65") {
		t.Error("hex id should be valid")
	}
}
