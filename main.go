package main

import (
	"github.com/onix-engine/onix"
	"github.com/onix-engine/onix/module"
	"github.com/onix-engine/onix/project"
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
	if err := app.OpenModuleWindow(plan.Spec, source, windowsvg.Decoder[windowsvg.Size128]{}); err != nil {
		panic(err)
	}
	if _, err := app.LoadModules[OnixContentProfile](plan, registry, OnixModuleOptions(source)); err != nil {
		panic(err)
	}
	if err := app.Run(); err != nil {
		panic(err)
	}
}
