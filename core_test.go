package main

import (
	"bytes"
	"crypto/rand"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

type sink struct {
	mu    sync.Mutex
	texts []string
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
	c, err := NewCore(dir, port, 45999, s.emit, func(from, text string) {
		s.mu.Lock()
		s.texts = append(s.texts, from+":"+text)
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
