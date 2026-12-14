package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"time"

	wr "github.com/wailsapp/wails/v2/pkg/runtime"
)

// App 是暴露给前端的方法集合。
type App struct {
	ctx     context.Context
	core    *Core
	initErr string
}

func NewApp() *App { return &App{} }

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	dir, _ := os.UserConfigDir()
	dir = filepath.Join(dir, "LanBeam")
	if d := os.Getenv("LANBEAM_HOME"); d != "" {
		dir = d
	}
	core, err := NewCore(dir, defaultHTTPPort, discoveryPort,
		func(name string, data any) { wr.EventsEmit(ctx, name, data) },
		func(from, text string) {
			if a.core != nil && a.core.Config().AutoCopy {
				wr.ClipboardSetText(ctx, text)
			}
			wr.EventsEmit(ctx, "text", map[string]any{"from": from, "text": text, "time": time.Now().UnixMilli()})
		})
	if err != nil {
		a.initErr = "网络服务启动失败：" + err.Error()
		return
	}
	a.core = core
}

func (a *App) shutdown(ctx context.Context) {
	if a.core != nil {
		a.core.Close()
	}
}

func (a *App) onSecondInstance(_ any) {
	wr.WindowUnminimise(a.ctx)
	wr.Show(a.ctx)
}

type State struct {
	Error  string   `json:"error"`
	Config Config   `json:"config"`
	OS     string   `json:"os"`
	IPs    []string `json:"ips"`
	Port   int      `json:"port"`
	Peers  []Peer   `json:"peers"`
}

func (a *App) GetState() State {
	s := State{Error: a.initErr, OS: goruntime.GOOS, IPs: localIPs(), Peers: []Peer{}}
	if a.core != nil {
		s.Config = a.core.Config()
		s.Port = a.core.port
		s.Peers = a.core.Peers()
	}
	return s
}

func (a *App) SetConfig(c Config) Config { return a.core.SetConfig(c) }

func (a *App) ChooseSaveDir() string {
	dir, err := wr.OpenDirectoryDialog(a.ctx, wr.OpenDialogOptions{Title: "选择接收文件保存位置", DefaultDirectory: a.core.Config().SaveDir})
	if err != nil {
		return ""
	}
	return dir
}

func (a *App) SendText(peerID, text string) error { return a.core.SendText(peerID, text) }

func (a *App) SendPaths(peerID string, paths []string) (string, error) {
	return a.core.SendPaths(peerID, paths)
}

func (a *App) PickFiles(peerID string) (string, error) {
	paths, err := wr.OpenMultipleFilesDialog(a.ctx, wr.OpenDialogOptions{Title: "选择要发送的文件"})
	if err != nil || len(paths) == 0 {
		return "", err
	}
	return a.core.SendPaths(peerID, paths)
}

func (a *App) PickFolder(peerID string) (string, error) {
	dir, err := wr.OpenDirectoryDialog(a.ctx, wr.OpenDialogOptions{Title: "选择要发送的文件夹"})
	if err != nil || dir == "" {
		return "", err
	}
	return a.core.SendPaths(peerID, []string{dir})
}

func (a *App) Cancel(id string)                   { a.core.Cancel(id) }
func (a *App) RespondOffer(reqID string, ok bool) { a.core.RespondOffer(reqID, ok) }
func (a *App) AddPeer(addr string) (Peer, error)  { return a.core.AddPeer(addr) }
func (a *App) RemovePeer(id string)               { a.core.RemovePeer(id) }

// OpenPath 用系统文件管理器打开目录，或选中文件。
func (a *App) OpenPath(p string) {
	st, err := os.Stat(p)
	if err != nil {
		p = filepath.Dir(p)
		st, err = os.Stat(p)
		if err != nil {
			return
		}
	}
	var cmd *exec.Cmd
	switch goruntime.GOOS {
	case "darwin":
		if st.IsDir() {
			cmd = exec.Command("open", p)
		} else {
			cmd = exec.Command("open", "-R", p)
		}
	case "windows":
		if st.IsDir() {
			cmd = exec.Command("explorer", p)
		} else {
			cmd = exec.Command("explorer", "/select,", p)
		}
	default:
		if !st.IsDir() {
			p = filepath.Dir(p)
		}
		cmd = exec.Command("xdg-open", p)
	}
	cmd.Start()
}
