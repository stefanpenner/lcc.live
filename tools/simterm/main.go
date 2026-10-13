// Command simterm shows the iOS Simulator in a Ghostty pane.
//
// It boots an iPhone, installs lcc.live, and opens the Rust preview.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	defer func() {
		if recover() != nil {
			fmt.Fprintln(os.Stderr, "simterm: failed")
			os.Exit(1)
		}
	}()
	os.Exit(realMain(os.Args[1:]))
}

func realMain(args []string) int {
	fs := flag.NewFlagSet("simterm", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	devices := fs.String("devices", "", "simctl JSON file. Print the pick and exit.")
	name := fs.String("name", "", "iPhone name. Default is the newest booted or Pro model.")
	app := fs.String("app", "", "Path of the .app to install.")
	bundle := fs.String("bundle", "lcc.live", "Bundle id to launch.")
	build := fs.Bool("build", false, "Build lcc before install.")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	if *devices != "" {
		raw, err := os.ReadFile(*devices)
		if err != nil {
			fmt.Fprintf(os.Stderr, "simterm: %v\n", err)
			return 1
		}
		list, err := ParseDevices(raw)
		if err != nil {
			fmt.Fprintf(os.Stderr, "simterm: %v\n", err)
			return 1
		}
		device, err := Pick(list, *name)
		if err != nil {
			fmt.Fprintf(os.Stderr, "simterm: %v\n", err)
			return 1
		}
		fmt.Printf("%s\t%s\t%s\n", device.UDID, device.Name, device.Runtime)
		return 0
	}

	root := workspace()
	o := opt{
		App:    *app,
		Bundle: *bundle,
		Name:   *name,
		Build:  *build,
	}
	if o.Build {
		o.Project = filepath.Join(root, "ios", "lcc.xcodeproj")
		o.Derived = filepath.Join(root, "ios", "build")
	}
	if o.App == "" && !o.Build {
		o.App = defaultApp(root)
	}

	url, err := runSession(context.Background(), o, execRun, startSimserve)
	if err != nil {
		fmt.Fprintf(os.Stderr, "simterm: %v\n", err)
		return 1
	}
	fmt.Println(url)
	return 0
}
