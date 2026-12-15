package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/playwright-community/playwright-go"
)

// Standalone Playwright driver installer used by Dockerfile so the heavy
// playwright-driver layer depends only on go.mod/third_party, never on app code.
func main() {
	dir := "/app/third_party/playwright-driver"
	if len(os.Args) > 1 && strings.TrimSpace(os.Args[1]) != "" {
		dir = strings.TrimSpace(os.Args[1])
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "mkdir %s: %v\n", dir, err)
		os.Exit(1)
	}
	if err := playwright.Install(&playwright.RunOptions{
		DriverDirectory:     dir,
		SkipInstallBrowsers: true,
		Verbose:             true,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "install playwright-driver: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("playwright-driver installed successfully")
}
