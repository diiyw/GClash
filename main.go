package main

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"syscall"

	"gclash/internal/desktop"
	"gclash/internal/emoji"
	"gclash/internal/logview"

	"github.com/onix-engine/onix"
	"github.com/onix-engine/onix/font"
	"github.com/onix-engine/onix/module"
	"github.com/onix-engine/onix/project"
	"github.com/onix-engine/onix/systray"
	"github.com/onix-engine/onix/text"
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
	application  onix.Application
	tray         systray.Tray
	window       *onix.App
	plan         *project.CompiledProject
	source       fs.FS
	registry     module.Registry
	session      *desktop.Session
	menuRevision uint64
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
	// Create the application window before the tray so AppKit starts in
	// regular desktop mode, with native window buttons and a Dock icon.
	app, err := d.newWindow()
	if err != nil {
		return err
	}
	d.tray.Title = plan.Spec.Window.Title
	d.tray.KeepAliveOnWindowClose = true
	d.tray.OnTrayOnly = func() {
		d.updateMenu()
		releaseWindowCaches()
		d.session.TrimIdleMemory()
	}
	d.tray.Menu = d.menu(true)
	icon := trayIcon
	if runtime.GOOS == "darwin" {
		icon = trayTemplateIcon
		d.tray.TemplateIcon = true
	}
	if err := d.tray.SetIconData[windowsvg.Decoder[trayIconSize]](icon); err != nil {
		log.Printf("加载托盘图标失败：%v", err)
	}
	err = d.tray.Open()
	hasTray := err == nil
	if hasTray {
		defer d.tray.Close()
	} else {
		log.Printf("系统托盘不可用，关闭窗口将最小化：%v", err)
	}
	d.session, err = desktop.Start(hasTray, quit)
	if err != nil {
		app.Destroy()
		return err
	}
	defer func() {
		if err := d.session.Stop(); err != nil {
			log.Printf("关闭内核失败：%v", err)
		}
	}()
	if err := d.addWindow(app); err != nil {
		return err
	}
	if !hasTray {
		d.application.BetweenFrames = ctx.Err
		stopWake := context.AfterFunc(ctx, app.RequestRender)
		defer stopWake()
		return d.application.Run()
	}
	d.updateMenu()
	d.application.OnReopen = d.showWindow
	d.application.BetweenFrames = func() error {
		if d.session.Engine.RoutingRevision() != d.menuRevision {
			d.updateMenu()
		}
		return ctx.Err()
	}
	// BetweenFrames is not called while the tray has no window.
	stopWake := context.AfterFunc(ctx, d.tray.Quit)
	defer stopWake()
	return d.application.RunWithTray(openedTray{&d.tray})
}

// The last window, its layouts and the renderer must be gone before this runs.
func releaseWindowCaches() {
	if err := text.DefaultFont().ReleaseGlyphCaches(); err != nil {
		log.Printf("释放字形缓存失败：%v", err)
	}
	emoji.Release()
	font.TrimSystemFallbackCaches()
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
	if err := app.AddSystem(onix.StagePostUpdate, logview.System()); err != nil {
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
	if err := d.application.Add(app, func() { d.window = nil }); err != nil {
		app.Destroy()
		return err
	}
	d.window = app
	// Drop temporary config and module-loading buffers before going idle.
	debug.FreeOSMemory()
	return nil
}

func (d *desktopApp) closeWindow() {
	if d.window != nil {
		d.window.RequestClose()
	}
}

func (d *desktopApp) showWindow() {
	// The Dock and tray can request the same window in quick succession.
	if d.window != nil {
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
