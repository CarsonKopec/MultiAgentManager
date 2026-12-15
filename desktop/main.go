// crew desktop: a window onto crew's runs for Windows, macOS and Linux. It
// drives the crew program through `crew api`, the same protocol the VS Code
// extension uses, and reuses that extension's run dashboard and team editor.
package main

import (
	"embed"
	"fmt"
	"os"
	"runtime"
	"slices"
	"time"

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
	if len(os.Args) == 3 && os.Args[1] == waitFlag {
		// Restarting after an update: the old copy holds the one-window
		// lock until it has quit.
		waitForExit(os.Args[2], 20*time.Second)
	}
	app := NewApp()
	app.quitOnStart = slices.Contains(os.Args[1:], quitFlag)
	var appMenu *menu.Menu
	if runtime.GOOS == "darwin" {
		// Without an Edit menu, copy and paste shortcuts do nothing on macOS.
		appMenu = menu.NewMenuFromItems(menu.AppMenu(), menu.EditMenu(), menu.WindowMenu())
	}
	// Where the system draws a backdrop (Mica, vibrancy), the window and page
	// are transparent and the page paints its own panels over it.
	backdrop := hasBackdrop()
	background := &options.RGBA{R: 10, G: 11, B: 14, A: 255}
	if backdrop {
		background.A = 0
	}
	err := wails.Run(&options.App{
		// On Windows the workspace header also hosts the window controls.
		Title:            "crew",
		Frameless:        runtime.GOOS == "windows",
		Width:            1320,
		Height:           860,
		MinWidth:         880,
		MinHeight:        560,
		BackgroundColour: background,
		StartHidden:      app.quitOnStart,
		AssetServer:      &assetserver.Options{Assets: assets},
		Menu:             appMenu,
		OnStartup:        app.startup,
		OnShutdown:       app.shutdown,
		Bind:             []interface{}{app},
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId:               "c7e0b3a2-crew-desktop",
			OnSecondInstanceLaunch: func(d options.SecondInstanceData) { app.secondInstance(d.Args) },
		},
		Windows: &windows.Options{
			Theme:                windows.SystemDefault,
			WebviewIsTransparent: backdrop,
			WindowIsTranslucent:  backdrop,
			BackdropType:         windows.Mica,
		},
		Mac: &mac.Options{
			// The traffic lights sit over the sidebar, as in other Mac apps.
			TitleBar:             mac.TitleBarHiddenInset(),
			WebviewIsTransparent: true,
			WindowIsTranslucent:  true,
			Appearance:           mac.DefaultAppearance,
			About:                &mac.AboutInfo{Title: "crew", Message: "Supervise teams of AI agents working on your repositories.\nVersion " + version, Icon: icon},
		},
		Linux: &linux.Options{Icon: icon, ProgramName: "crew", WebviewGpuPolicy: linux.WebviewGpuPolicyOnDemand},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "crew desktop:", err)
		os.Exit(1)
	}
}
