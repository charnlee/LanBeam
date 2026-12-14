<p align="center">
  <img src="build/appicon.png" width="112" alt="LanBeam">
</p>

<h1 align="center">LanBeam · 邻传</h1>

<p align="center">
  <b>同一网络，随手就传。</b><br>
  轻量的局域网互传工具：自动发现设备，互传文件、文件夹和文本。不用登录，不经过云端。
</p>

<p align="center">
  <img alt="platform" src="https://img.shields.io/badge/platform-macOS%20%7C%20Windows-2f6bff">
  <img alt="size" src="https://img.shields.io/badge/size-~10MB-18a058">
  <img alt="license" src="https://img.shields.io/badge/license-MIT-lightgrey">
  <img alt="go" src="https://img.shields.io/badge/Go-Wails-00ADD8">
</p>

<p align="center">
  <img src="docs/screenshot.png" width="760" alt="LanBeam 截图">
</p>

---

## 为什么用 LanBeam

手机能隔空投送，但 Mac 和 Windows 之间传个文件、发段文字，往往还得借助聊天软件，或者插 U 盘。LanBeam 只做这一件事，并且尽量做得简单：

- **打开即用**：同一局域网里的设备会自动出现在列表中，不用注册，也不用配对
- **文本、剪贴板互通**：一键把剪贴板发给对方，对方收到后自动写入剪贴板，直接粘贴就行
- **文件、文件夹都能传**：可以多选，也可以直接拖进窗口；显示进度和速度，随时可以取消
- **数据不出局域网**：设备之间直连传输，不经过任何服务器
- **轻量**：基于 Go 和系统自带的 WebView，安装包大约 10MB，启动只要一瞬间

## 功能

| | |
| --- | --- |
| 🔍 设备发现 | 通过 UDP 广播自动发现；广播被屏蔽的网络可以手动输入 IP 添加 |
| 📋 文本 / 剪贴板 | 发送任意文本或当前剪贴板；接收时可以自动复制（可关闭） |
| 📁 文件 / 文件夹 | 多文件、整个文件夹（保留目录结构）、拖拽发送、进度与速度、取消 |
| 🛡️ 安全接收 | 同名文件自动改名，不会覆盖；拦截 `../` 之类的越界路径；可开启"接收前确认" |
| 🖥️ 跨平台 | macOS（Intel / Apple 芯片）和 Windows 10/11 可以互传 |

## 下载

到 [Releases](../../releases) 下载最新版本：

| 平台 | 文件 | 首次打开 |
| --- | --- | --- |
| macOS 10.13+（通用版） | `LanBeam-macOS-universal.zip` | 解压后拖进"应用程序"。应用没有签名，第一次需要**右键 → 打开** |
| Windows 10/11 x64 | `LanBeam-Windows-x64.zip` | 解压后运行 `LanBeam.exe`。SmartScreen 提示时选"更多信息 → 仍要运行"；防火墙弹窗请选**允许** |

> Windows 需要 WebView2 运行时：Win11 自带，Win10 绝大多数也已经装好；如果缺少，程序会提示下载。

## 使用

1. 在两台电脑上都打开 LanBeam，确保它们连在同一个 Wi-Fi 或局域网
2. 左侧"附近设备"里出现对方后，点击选中
3. 输入文本后按 ⌘/Ctrl + Enter，或者点"发送剪贴板"；文件可以直接拖进窗口

接收的文件默认保存在 `下载/LanBeam`，可以在**设置**里修改。

### 找不到设备？

- 确认两台设备在同一网段（比如都是 `192.168.1.x`）
- 有些公司网络或访客 Wi-Fi 会隔离设备或屏蔽广播，这种情况可以在左下角**手动输入对方 IP**（对方的 IP 显示在它左上角的本机信息里）
- 检查防火墙是否放行了下面两个端口：

| 端口 | 用途 |
| --- | --- |
| UDP 45677 | 设备发现 |
| TCP 45678 | 数据传输（被占用时自动换成随机端口） |

## 安全说明

LanBeam 面向家庭和办公室这类可信的局域网，**传输没有加密，也没有配对验证**：同一网络里任何运行 LanBeam 的设备都可以给你发送内容。在公共网络中使用时，建议在设置里开启**接收文件前需要我确认**。

## 从源码构建

需要 Go 1.26+ 和 [Wails v2](https://wails.io)：

```bash
go install github.com/wailsapp/wails/v2/cmd/wails@latest

go test ./...       # 核心收发逻辑测试
wails dev           # 开发模式

# 在 macOS 上可以同时构建两个平台
wails build -platform darwin/universal -clean -trimpath -ldflags "-s -w"
wails build -platform windows/amd64 -trimpath -ldflags "-s -w"
```

推送 `v*` 标签时，GitHub Actions 会自动构建并发布 Release（见 `.github/workflows/release.yml`）。

在同一台机器上运行两个实例调试：

```bash
LANBEAM_MULTI=1 LANBEAM_HOME=/tmp/lanbeam-b ./build/bin/LanBeam.app/Contents/MacOS/LanBeam
```

### 项目结构

```
├── main.go          # Wails 窗口与启动配置
├── app.go           # 暴露给前端的方法（对话框、剪贴板、打开目录）
├── core.go          # HTTP 收发、传输请求与确认、路径安全、配置
├── discovery.go     # UDP 广播设备发现
├── core_test.go     # 端到端测试
└── frontend/dist    # 界面：纯 HTML / CSS / JS，无需构建
```

### 协议简述

1. 每台设备每 3 秒向局域网广播一次 `hello`（包含 ID、名称、系统、端口），12 秒没有收到就视为离线
2. 文本：`POST /api/text`
3. 文件：先 `POST /api/offer` 提交文件清单（接收方可以确认或拒绝），拿到 token 后逐个 `POST /api/file` 流式上传

## License

[MIT](LICENSE)
