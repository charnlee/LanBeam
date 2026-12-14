package main

import "os"

// markDownloaded 写入 Zone.Identifier（网络标记），打开时由 SmartScreen / Office 按“来自网络”的文件处理。
func markDownloaded(path string) {
	os.WriteFile(path+":Zone.Identifier", []byte("[ZoneTransfer]\r\nZoneId=3\r\n"), 0o644)
}
