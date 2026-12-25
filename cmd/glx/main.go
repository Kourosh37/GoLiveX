package main

import (
	"fmt"
	"os"
	"runtime"
)

var version = "dev"

func main() {
	if len(os.Args) == 2 {
		switch os.Args[1] {
		case "version":
			fmt.Printf("GoLiveX %s (%s/%s)\n", version, runtime.GOOS, runtime.GOARCH)
			return
		case "update":
			if err := update(); err != nil {
				fmt.Fprintln(os.Stderr, "Update failed:", err)
				os.Exit(1)
			}
			return
		}
	}
	fmt.Fprintln(os.Stderr, "Usage: glx version | glx update")
	os.Exit(2)
}
