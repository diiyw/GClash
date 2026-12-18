// Command gclash-build packages GClash for one desktop platform using the
// Onix release builder. It fixes the application name so GitHub Actions's
// checkout directory never leaks into artifact names or installer metadata.
package main

import (
	"flag"
	"fmt"
	"os"
	"runtime"

	"github.com/onix-engine/onix/editor"
)

func main() {
	flags := flag.NewFlagSet("gclash-build", flag.ContinueOnError)
	platform := flags.String("platform", runtime.GOOS, "windows, macos or linux")
	format := flags.String("package", "", "platform package format")
	arch := flags.String("arch", "universal", "macOS architecture")
	if err := flags.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: gclash-build [-platform TARGET] [-package FORMAT] [-arch ARCH]")
		os.Exit(2)
	}
	options := editor.DefaultBuildOptions(".")
	options.AppName = "GClash"
	options.WebTitle = "GClash"
	options.Platform = editor.BuildPlatform(*platform)
	if options.Platform == editor.BuildPlatformWindows {
		// The portable ZIP and MSI must also run on machines without MinGW.
		if err := os.Setenv("CGO_LDFLAGS", os.Getenv("CGO_LDFLAGS")+" -static"); err != nil {
			fmt.Fprintln(os.Stderr, "configure Windows linker:", err)
			os.Exit(1)
		}
	}
	options.Mode = editor.BuildModeRelease
	options.PackageFormat = editor.BuildPackageFormat(*format)
	options.Architecture = editor.BuildArchitecture(*arch)
	options.Progress = func(p editor.BuildProgress) {
		if p.Message != "" {
			fmt.Fprintln(os.Stderr, p.Message)
		}
	}
	artifact, err := editor.BuildProject(options)
	if err != nil {
		fmt.Fprintln(os.Stderr, "build:", err)
		os.Exit(1)
	}
	fmt.Fprintln(os.Stderr, "Built "+artifact)
}
