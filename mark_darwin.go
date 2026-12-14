package main

import (
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

// markDownloaded 给收到的文件加上隔离标记，打开时由 Gatekeeper 按“从网络下载”的文件检查。
func markDownloaded(path string) {
	v := fmt.Sprintf("0081;%x;LanBeam;", time.Now().Unix())
	unix.Setxattr(path, "com.apple.quarantine", []byte(v), 0)
}
