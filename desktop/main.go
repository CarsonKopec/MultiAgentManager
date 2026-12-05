// crew desktop: a window onto crew's runs for Windows, macOS and Linux. It
// drives the crew program through `crew api`, the same protocol the VS Code
// extension uses, and reuses that extension's run dashboard and team editor.
package main

import (
	"embed"
	"fmt"
	"os"
	"runtime"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/menu"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/linux"
	"github.com/wailsapp/wails/v2/pkg/options/mac"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
)

//go:embed all:frontend/dist
var assets embed.FS

//go:embed build/appicon.png
var icon []byte

func main() {
	if len(os.Args) == 3 && os.Args[1] == printEnvFlag {
		printEnv(os.Args[2])
		return
	}
	app := NewApp()
	var appMenu *menu.Menu
	if runtime.GOOS == "darwin" {
		// Without an Edit menu, copy and paste shortcuts do nothing on macOS.
		appMenu = menu.NewMenuFromItems(menu.AppMenu(), menu.EditMenu(), menu.WindowMenu())
	}
	err := wails.Run(&options.App{
		Title:            "crew",
		Width:            1320,
		Height:           860,
		MinWidth:         880,
		MinHeight:        560,
		BackgroundColour: &options.RGBA{R: 30, G: 30, B: 30, A: 255},
		AssetServer:      &assetserver.Options{Assets: assets},
		Menu:             appMenu,
		OnStartup:        app.startup,
		OnShutdown:       app.shutdown,
		Bind:             []interface{}{app},
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId:               "c7e0b3a2-crew-desktop",
			OnSecondInstanceLaunch: func(options.SecondInstanceData) { app.secondInstance() },
		},
		Windows: &windows.Options{Theme: windows.SystemDefault},
		Mac: &mac.Options{
			Appearance: mac.DefaultAppearance,
			About:      &mac.AboutInfo{Title: "crew", Message: "Supervise teams of AI agents working on your repositories.\nVersion " + version, Icon: icon},
		},
		Linux: &linux.Options{Icon: icon, ProgramName: "crew", WebviewGpuPolicy: linux.WebviewGpuPolicyOnDemand},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "crew desktop:", err)
		os.Exit(1)
	}
}
