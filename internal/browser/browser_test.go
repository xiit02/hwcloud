package browser

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestDefaultBrowserArgsAndEnvOverride(t *testing.T) {
	args := defaultBrowserArgs()
	if !slices.Contains(args, "--disable-blink-features=AutomationControlled") {
		t.Fatalf("missing anti-automation flag in args: %v", args)
	}
	if runtime.GOOS == "linux" {
		for _, want := range []string{"--no-sandbox", "--disable-dev-shm-usage", "--disable-gpu"} {
			if !slices.Contains(args, want) {
				t.Fatalf("linux args must include %s, got %v", want, args)
			}
		}
	}

	fakeChrome := filepath.Join(t.TempDir(), "fake-chromium")
	if err := os.WriteFile(fakeChrome, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CHROME_PATH", fakeChrome)
	execPath, ch := findSystemBrowser()
	if execPath != fakeChrome || ch != "" {
		t.Fatalf("expected CHROME_PATH override (%q, \"\"), got (%q, %q)", fakeChrome, execPath, ch)
	}
}
