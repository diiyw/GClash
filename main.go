package main

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"syscall"

	"gclash/internal/emoji"

	"github.com/onix-engine/onix"
	"github.com/onix-engine/onix/module"
	"github.com/onix-engine/onix/project"
	"github.com/onix-engine/onix/scene"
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
	plan, source, err := project.OpenModuleProject()
	if err != nil {
		panic(err)
	}
	registry, err := OnixRegistry()
	if err != nil {
		panic(err)
	}
	app := onix.NewApp()
	app.SetRenderMode(onix.RenderOnDemand)
	if err := OnixInstallSystems(app); err != nil {
		panic(err)
	}
	scene.RegisterSpriteLayersRenderer2D(app.World)
	if err := app.AddSystem(onix.StagePostUpdate, emoji.FieldSystem()); err != nil {
		panic(err)
	}
	if runtime.GOOS == "windows" {
		// Use native corners without requiring alpha composition on Windows.
		plan.Spec.Window.CornerRadius = 8
	}
	if err := app.OpenModuleWindow(plan.Spec, source, windowsvg.Decoder[windowsvg.Size128]{}); err != nil {
		panic(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	if _, err := app.LoadModules[OnixContentProfile](plan, registry, OnixModuleOptions(source)); err != nil {
		panic(err)
	}
	// Check for termination on the window thread, including while minimized.
	application := &onix.Application{BetweenFrames: ctx.Err}
	if err := application.Add(app, nil); err != nil {
		app.Destroy()
		panic(err)
	}
	// Drop temporary config and module-loading buffers before the on-demand
	// render loop goes idle. Steady-state collection stays with the runtime.
	debug.FreeOSMemory()
	stopWake := context.AfterFunc(ctx, app.RequestRender)
	defer stopWake()
	if err := application.Run(); err != nil && !errors.Is(err, context.Canceled) {
		panic(err)
	}
}
