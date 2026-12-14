package main

import (
	"embed"
	"os"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/mac"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	app := NewApp()
	opts := &options.App{
		Title:            "LanBeam 邻传",
		Width:            980,
		Height:           660,
		MinWidth:         760,
		MinHeight:        500,
		AssetServer:      &assetserver.Options{Assets: assets},
		BackgroundColour: &options.RGBA{R: 245, G: 246, B: 248, A: 255},
		OnStartup:        app.startup,
		OnShutdown:       app.shutdown,
		Bind:             []interface{}{app},
		DragAndDrop:      &options.DragAndDrop{EnableFileDrop: true, DisableWebViewDrop: true},
		Mac: &mac.Options{
			TitleBar: mac.TitleBarHiddenInset(),
			About:    &mac.AboutInfo{Title: "LanBeam 邻传", Message: "同一网络，随手就传。\n局域网文件与文本互传工具。"},
		},
		Windows: &windows.Options{},
	}
	if os.Getenv("LANBEAM_MULTI") == "" {
		opts.SingleInstanceLock = &options.SingleInstanceLock{
			UniqueId:               "io.github.lanbeam",
			OnSecondInstanceLaunch: func(options.SecondInstanceData) { app.onSecondInstance() },
		}
	}
	if err := wails.Run(opts); err != nil {
		println(err.Error())
	}
}
