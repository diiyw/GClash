package main

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"os"
	"os/signal"
	"path"
	"runtime"
	"runtime/debug"
	"syscall"

	"gclash/internal/desktop"
	"gclash/internal/emoji"

	"github.com/onix-engine/onix"
	"github.com/onix-engine/onix/module"
	"github.com/onix-engine/onix/project"
	"github.com/onix-engine/onix/systray"
	windowsvg "github.com/onix-engine/onix/window/codec/svg"
)

// Main forwards generated HTML input to the single app module. Keyboard input
// is not needed: every control in the window is a DOM control.
type Main struct{}

func (*Main) OnMessage(c *module.Context, message module.Message) error {
	if message.Topic == module.InputTopic {
		return c.Forward("app", message)
	}
	return nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	if err := run(ctx, stop); err != nil && !errors.Is(err, context.Canceled) {
		panic(err)
	}
}

type desktopApp struct {
	application onix.Application
	tray        systray.Tray
	window      *onix.App
	plan        *project.CompiledProject
	source      fs.FS
	registry    module.Registry
}

func run(ctx context.Context, quit func()) error {
	plan, source, err := project.OpenModuleProject()
	if err != nil {
		return err
	}
	registry, err := OnixRegistry()
	if err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		// Use native corners without requiring alpha composition on Windows.
		plan.Spec.Window.CornerRadius = 8
	}
	d := &desktopApp{plan: plan, source: source, registry: registry}
	d.application.BetweenFrames = ctx.Err
	// Create the application window before the tray so AppKit starts in
	// regular desktop mode, with native window buttons and a Dock icon.
	app, err := d.newWindow()
	if err != nil {
		return err
	}
	d.tray.Title = plan.Spec.Window.Title
	d.tray.KeepAliveOnWindowClose = true
	d.tray.Menu = d.menu(true)
	icon, err := fs.ReadFile(source, path.Join("resources", plan.Spec.Window.Icon))
	if err == nil {
		err = d.tray.SetIconData[windowsvg.Decoder[windowsvg.Size128]](icon)
	}
	if err != nil {
		log.Printf("加载托盘图标失败：%v", err)
	}
	err = d.tray.Open()
	hasTray := err == nil
	if hasTray {
		defer d.tray.Close()
	} else {
		log.Printf("系统托盘不可用，关闭窗口将最小化：%v", err)
	}
	shutdown, err := desktop.Start(hasTray, quit)
	if err != nil {
		app.Destroy()
		return err
	}
	defer func() {
		if err := shutdown(); err != nil {
			log.Printf("关闭内核失败：%v", err)
		}
	}()
	if err := d.addWindow(app); err != nil {
		return err
	}
	if !hasTray {
		stopWake := context.AfterFunc(ctx, app.RequestRender)
		defer stopWake()
		return d.application.Run()
	}
	// BetweenFrames is not called while the tray has no window.
	stopWake := context.AfterFunc(ctx, d.tray.Quit)
	defer stopWake()
	return d.application.RunWithTray(openedTray{&d.tray})
}

// Probe tray availability before loading the UI. Onix owns dispatch and
// cleanup once the event loop starts.
type openedTray struct{ *systray.Tray }

func (openedTray) Open() error { return nil }

func (d *desktopApp) newWindow() (*onix.App, error) {
	app := onix.NewApp()
	app.SetRenderMode(onix.RenderOnDemand)
	if err := OnixInstallSystems(app); err != nil {
		return nil, err
	}
	if err := emoji.Install(app); err != nil {
		return nil, err
	}
	if err := OnixOpenWindow(app, d.plan.Spec, d.source); err != nil {
		app.Destroy()
		return nil, err
	}
	return app, nil
}

func (d *desktopApp) addWindow(app *onix.App) error {
	if _, err := app.LoadModules[OnixContentProfile](d.plan, d.registry, OnixModuleOptions(d.source)); err != nil {
		app.Destroy()
		return err
	}
	if err := d.application.Add(app, func() {
		d.window = nil
		d.updateMenu()
	}); err != nil {
		app.Destroy()
		return err
	}
	d.window = app
	// Drop temporary config and module-loading buffers before going idle.
	debug.FreeOSMemory()
	return nil
}

func (d *desktopApp) menu(open bool) []systray.Item {
	label := "显示主窗口"
	if open {
		label = "关闭主窗口"
	}
	return []systray.Item{
		{Label: label, Action: d.toggleWindow},
		{Separator: true},
		{Label: "退出 GClash", Action: d.tray.Quit},
	}
}

func (d *desktopApp) updateMenu() {
	if err := d.tray.SetMenu(d.menu(d.window != nil)); err != nil {
		log.Printf("更新托盘菜单失败：%v", err)
	}
}

func (d *desktopApp) toggleWindow() {
	if d.window != nil {
		d.window.RequestClose()
		return
	}
	app, err := d.newWindow()
	if err == nil {
		err = d.addWindow(app)
	}
	if err != nil {
		log.Printf("打开主窗口失败：%v", err)
		return
	}
	d.updateMenu()
}
