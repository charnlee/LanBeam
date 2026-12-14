package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	wr "github.com/wailsapp/wails/v2/pkg/runtime"
)

const version = "1.1.0"

// App 是暴露给前端的方法集合。
type App struct {
	ctx     context.Context
	core    *Core
	dataDir string
	initErr string

	notifyOnce sync.Once
	notifyInit bool
	histMu     sync.Mutex
}

func NewApp() *App { return &App{} }

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	dir, _ := os.UserConfigDir()
	a.dataDir = filepath.Join(dir, "LanBeam")
	if d := os.Getenv("LANBEAM_HOME"); d != "" {
		a.dataDir = d
	}
	discPort := discoveryPort
	if v, err := strconv.Atoi(os.Getenv("LANBEAM_DISCOVERY_PORT")); err == nil && v > 0 {
		discPort = v // 仅用于开发调试：与正在运行的正式版隔离
	}
	core, err := NewCore(a.dataDir, defaultHTTPPort, discPort,
		func(name string, data any) { wr.EventsEmit(ctx, name, data) },
		func(fromID, from, text string) {
			copied := false
			// 只自动复制已确认身份的设备发来的文本
			if a.core != nil && a.core.Config().AutoCopy && fromID != "" {
				wr.ClipboardSetText(ctx, text)
				copied = true
			}
			wr.EventsEmit(ctx, "text", map[string]any{"fromId": fromID, "from": from, "text": text, "copied": copied, "time": time.Now().UnixMilli()})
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

func (a *App) onSecondInstance() {
	wr.WindowUnminimise(a.ctx)
	wr.Show(a.ctx)
}

type State struct {
	Error   string   `json:"error"`
	Version string   `json:"version"`
	Config  Config   `json:"config"`
	OS      string   `json:"os"`
	IPs     []string `json:"ips"`
	Port    int      `json:"port"`
	Peers   []Peer   `json:"peers"`
}

func (a *App) GetState() State {
	s := State{Error: a.initErr, Version: version, OS: goruntime.GOOS, IPs: localIPs(), Peers: []Peer{}}
	if a.core != nil {
		s.Config = a.core.Config()
		s.Port = a.core.port
		s.Peers = a.core.Peers()
	}
	return s
}

var errNotReady = errors.New("网络服务未启动，请重启应用")

func (a *App) ready() bool { return a.core != nil }

func (a *App) SetConfig(c Config) Config {
	if !a.ready() {
		return c
	}
	return a.core.SetConfig(c)
}

func (a *App) ChooseSaveDir() string {
	if !a.ready() {
		return ""
	}
	dir, err := wr.OpenDirectoryDialog(a.ctx, wr.OpenDialogOptions{Title: "选择接收文件保存位置", DefaultDirectory: a.core.Config().SaveDir})
	if err != nil {
		return ""
	}
	return dir
}

func (a *App) SendText(peerID, text string) error {
	if !a.ready() {
		return errNotReady
	}
	return a.core.SendText(peerID, text)
}

func (a *App) SendPaths(peerID string, paths []string) (string, error) {
	if !a.ready() {
		return "", errNotReady
	}
	return a.core.SendPaths(peerID, paths)
}

// PickFiles / PickFolder 只负责选择，返回路径；由前端调用 SendPaths 发送，便于失败后重试。
func (a *App) PickFiles() []string {
	paths, _ := wr.OpenMultipleFilesDialog(a.ctx, wr.OpenDialogOptions{Title: "选择要发送的文件"})
	return paths
}

func (a *App) PickFolder() []string {
	dir, _ := wr.OpenDirectoryDialog(a.ctx, wr.OpenDialogOptions{Title: "选择要发送的文件夹"})
	if dir == "" {
		return nil
	}
	return []string{dir}
}

func (a *App) Cancel(id string) {
	if a.ready() {
		a.core.Cancel(id)
	}
}

func (a *App) RespondOffer(reqID string, ok bool) {
	if a.ready() {
		a.core.RespondOffer(reqID, ok)
	}
}

func (a *App) AddPeer(addr string) (Peer, error) {
	if !a.ready() {
		return Peer{}, errNotReady
	}
	return a.core.AddPeer(addr)
}

func (a *App) RemovePeer(id string) {
	if a.ready() {
		a.core.RemovePeer(id)
	}
}

// ---------- 聊天记录 ----------

func (a *App) historyPath() string { return filepath.Join(a.dataDir, "history.json") }

func (a *App) LoadHistory() string {
	a.histMu.Lock()
	defer a.histMu.Unlock()
	b, err := os.ReadFile(a.historyPath())
	if err != nil {
		return ""
	}
	return string(b)
}

func (a *App) SaveHistory(data string) error {
	a.histMu.Lock()
	defer a.histMu.Unlock()
	os.MkdirAll(a.dataDir, 0o755)
	tmp := a.historyPath() + ".tmp"
	if err := os.WriteFile(tmp, []byte(data), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, a.historyPath())
}

// ---------- 系统通知 ----------

func (a *App) Notify(title, body string) {
	// 初始化与首次请求权限只做一次；之后每次检查授权状态，用户在系统设置里改了也能生效
	a.notifyOnce.Do(func() {
		if wr.InitializeNotifications(a.ctx) != nil || !wr.IsNotificationAvailable(a.ctx) {
			return
		}
		a.notifyInit = true
		if ok, _ := wr.CheckNotificationAuthorization(a.ctx); !ok {
			wr.RequestNotificationAuthorization(a.ctx)
		}
	})
	if !a.notifyInit {
		return
	}
	if ok, _ := wr.CheckNotificationAuthorization(a.ctx); ok {
		wr.SendNotification(a.ctx, wr.NotificationOptions{ID: newID(), Title: title, Body: body})
	}
}

// ---------- 打开文件 ----------

// OpenFile 用系统默认程序打开文件或目录。可执行类文件来自局域网里的其它设备，
// 不直接运行，改为在文件夹中显示。
func (a *App) OpenFile(p string) error {
	if _, err := os.Stat(p); err != nil {
		return errors.New("文件已不存在")
	}
	if !safeToOpen(p) {
		a.OpenPath(p)
		return errors.New("出于安全考虑，这类文件不会直接打开，已在文件夹中显示")
	}
	var cmd *exec.Cmd
	switch goruntime.GOOS {
	case "darwin":
		cmd = exec.Command("open", p)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", p)
	default:
		cmd = exec.Command("xdg-open", p)
	}
	return cmd.Start()
}

// safeExt 是允许直接用默认程序打开的类型（白名单）：文档、图片、音视频、纯文本、zip。
// 其它类型（可执行文件、脚本、快捷方式、磁盘映像、带宏的文档等）只在文件夹中显示。
var safeExt = map[string]bool{}

func init() {
	for _, e := range strings.Fields(`pdf txt md rtf csv log doc docx xls xlsx ppt pptx odt ods odp pages numbers key epub
		png jpg jpeg gif webp heic heif bmp tif tiff avif
		mp3 wav flac m4a aac ogg opus mp4 mov m4v mkv avi webm wmv zip`) {
		safeExt["."+e] = true
	}
}

// safeToOpen 判断能否直接打开。去掉 Windows 会忽略的结尾点和空格后再看扩展名；
// 目录只有不带扩展名的普通文件夹才直接打开（排除 .app 等程序包）。
func safeToOpen(p string) bool {
	base := strings.TrimRight(filepath.Base(strings.TrimRight(p, `/\`)), ". ")
	if strings.ContainsRune(base, ':') {
		return false
	}
	ext := strings.ToLower(filepath.Ext(base))
	if st, err := os.Stat(p); err == nil && st.IsDir() {
		return ext == ""
	}
	return safeExt[ext]
}

// OpenPath 在文件管理器中显示：目录直接打开，文件则选中。
func (a *App) OpenPath(p string) {
	st, err := os.Stat(p)
	if err != nil {
		p = filepath.Dir(p)
		if st, err = os.Stat(p); err != nil {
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

func (a *App) OpenSaveDir() {
	if !a.ready() {
		return
	}
	dir := a.core.Config().SaveDir
	os.MkdirAll(dir, 0o755)
	a.OpenPath(dir)
}

// Confirm 弹出系统确认框（WebView 里的 window.confirm 在 macOS 上不可用）。
func (a *App) Confirm(title, message, okLabel string) bool {
	res, err := wr.MessageDialog(a.ctx, wr.MessageDialogOptions{
		Type:          wr.QuestionDialog,
		Title:         title,
		Message:       message,
		Buttons:       []string{okLabel, "取消"},
		DefaultButton: okLabel,
		CancelButton:  "取消",
	})
	return err == nil && (res == okLabel || res == "Yes" || res == "Ok")
}
