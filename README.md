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
- **像聊天一样传东西**：每台设备一个对话，收发记录都留着，设备离线后也能查看
- **文本、剪贴板互通**：一键把剪贴板发给对方，对方收到后自动写入剪贴板，直接粘贴就行
- **文件、文件夹都能传**：可以多选，也可以直接拖进窗口或拖到某台设备上；显示进度、速度和剩余时间，双方都能取消
- **数据不出局域网**：设备之间直连传输，不经过任何服务器
- **轻量**：基于 Go 和系统自带的 WebView，安装包大约 10MB，启动只要一瞬间

## 功能

| | |
| --- | --- |
| 🔍 设备发现 | 通过 UDP 广播自动发现；广播被屏蔽的网络可以手动输入 IP 添加 |
| 💬 对话式记录 | 每台设备一个对话，未读提醒，记录本地保存；链接可以直接点开，发送失败可以重试 |
| 📋 文本 / 剪贴板 | 发送任意文本或当前剪贴板；接收时可以自动复制（可关闭） |
| 📁 文件 / 文件夹 | 多文件、整个文件夹（保留目录结构）、拖拽发送、进度 / 速度 / 剩余时间、取消与重发 |
| 🔔 系统通知 | 窗口在后台时，收到文本或文件会弹出通知（可关闭） |
| 🌗 深色模式 | 跟随系统外观自动切换 |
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
3. 输入文本后按 Enter 发送（Shift + Enter 换行），或者点"剪贴板"；文件可以直接拖进窗口，也可以拖到左侧的某台设备上

### 快捷键

| 操作 | macOS | Windows |
| --- | --- | --- |
| 发送文本 | Enter | Enter |
| 换行 | Shift + Enter | Shift + Enter |
| 发送文件 | ⌘ + O | Ctrl + O |
| 发送剪贴板 | ⌘ + Shift + V | Ctrl + Shift + V |
| 打开设置 | ⌘ + , | Ctrl + , |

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

LanBeam 面向家庭和办公室这类可信的局域网，**传输没有加密，也没有配对验证**：同一网络里任何运行 LanBeam 的设备都可以给你发送内容。在公共网络中使用时，建议在设置里开启**接收文件前确认**。

已有的防护：

- **路径与文件**：拦截越界路径（`../`），同名文件不覆盖；收到的文件带上系统的"来自网络"标记（macOS 隔离属性 / Windows Zone.Identifier），由 Gatekeeper / SmartScreen 照常检查
- **不直接运行**：只有文档、图片、音视频等白名单类型可以一键打开，可执行文件、脚本、磁盘映像等只会在文件夹中显示
- **设备身份**：通过广播或手动添加认识的设备，请求必须来自它的地址，否则消息会单独显示为"（未验证）"，也不会自动复制到剪贴板；主动联系你的陌生设备与已知设备分开记录，不能冒充或改写已知设备的地址
- **网页**：拒绝浏览器发起的请求，网页无法借本机往剪贴板写内容或塞文件
- **显示**：对方发来的名称和文本一律按纯文本显示

**已知限制**：设备之间没有密钥配对，无法从密码学上证明"对方就是它声称的那台设备"。上面的措施能挡住常见的冒充方式，但不能替代加密和配对，请不要在不可信的网络中用它传送敏感内容。

> v1.0.x 发来的消息不带设备身份，在 v1.1 中会显示为"（未验证）"。建议所有设备都升级到 v1.1。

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

在同一台机器上运行两个实例调试（`LANBEAM_DISCOVERY_PORT` 可以与正在使用的正式版隔离）：

```bash
open -n build/bin/LanBeam.app --env LANBEAM_MULTI=1 --env LANBEAM_HOME=/tmp/lanbeam-a --env LANBEAM_DISCOVERY_PORT=46677
open -n build/bin/LanBeam.app --env LANBEAM_MULTI=1 --env LANBEAM_HOME=/tmp/lanbeam-b --env LANBEAM_DISCOVERY_PORT=46677
```

### 项目结构

```
├── main.go          # Wails 窗口与启动配置
├── app.go           # 暴露给前端的方法（对话框、通知、聊天记录、打开文件）
├── core.go          # HTTP 收发、传输请求与确认、路径安全、配置
├── discovery.go     # UDP 广播设备发现
├── core_test.go     # 端到端测试
└── frontend/dist    # 界面：纯 HTML / CSS / JS，无需构建
```

### 协议简述

1. 每台设备每 3 秒向局域网广播一次 `hello`（包含 ID、名称、系统、端口），12 秒没有收到就视为离线
2. 文本：`POST /api/text`（附带发送方 ID 和端口，方便接收方回传）
3. 文件：先 `POST /api/offer` 提交文件清单（接收方可以确认或拒绝），拿到 token 后逐个 `POST /api/file` 流式上传；`/api/cancel`、`/api/status` 用于取消和查询结束原因

## License

[MIT](LICENSE)
