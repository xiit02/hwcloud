package browser

import (
	"errors"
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

	fakeChromium := filepath.Join(t.TempDir(), "fake-chromium-2")
	if err := os.WriteFile(fakeChromium, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CHROME_PATH", "")
	t.Setenv("CHROMIUM_PATH", fakeChromium)
	if got := FindSystemExecutable(); got != fakeChromium {
		t.Fatalf("expected CHROMIUM_PATH override %q, got %q", fakeChromium, got)
	}
}

func TestWindowsBrowserDetectionPriority(t *testing.T) {
	noLookPath := func(string) (string, error) { return "", errors.New("not in PATH") }
	mk := func(p string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// 1. Edge fallback when neither Chrome nor Chromium exists
	root1 := t.TempDir()
	edgeBin := mk(filepath.Join(root1, "Microsoft", "Edge", "Application", "msedge.exe"))
	if got := findWindowsBrowserIn([]string{root1}, nil, noLookPath); got != edgeBin {
		t.Fatalf("expected Edge fallback %q, got %q", edgeBin, got)
	}

	// 2. Existing ms-playwright chromium-* beats Edge and selects newest revision
	pwRoot := t.TempDir()
	_ = mk(filepath.Join(pwRoot, "chromium-1180", "chrome-win64", "chrome.exe"))
	newestPW := mk(filepath.Join(pwRoot, "chromium-1228", "chrome-win64", "chrome.exe"))
	if got := findWindowsBrowserIn([]string{root1}, []string{pwRoot}, noLookPath); got != newestPW {
		t.Fatalf("expected newest playwright chromium %q, got %q", newestPW, got)
	}

	// 3. Standalone Chromium beats ms-playwright & Edge
	chromiumBin := mk(filepath.Join(root1, "Chromium", "Application", "chrome.exe"))
	if got := findWindowsBrowserIn([]string{root1}, []string{pwRoot}, noLookPath); got != chromiumBin {
		t.Fatalf("expected standalone Chromium %q, got %q", chromiumBin, got)
	}

	// 4. PATH chromium.exe works when no standard install dir exists
	pathRoot := t.TempDir()
	pathChromium := mk(filepath.Join(pathRoot, "chromium.exe"))
	lookChromium := func(name string) (string, error) {
		if name == "chromium.exe" {
			return pathChromium, nil
		}
		return "", errors.New("not found")
	}
	if got := findWindowsBrowserIn([]string{t.TempDir()}, nil, lookChromium); got != pathChromium {
		t.Fatalf("expected PATH chromium.exe %q, got %q", pathChromium, got)
	}

	// 5. Google Chrome takes top priority over Chromium & Edge
	chromeBin := mk(filepath.Join(root1, "Google", "Chrome", "Application", "chrome.exe"))
	if got := findWindowsBrowserIn([]string{root1}, []string{pwRoot}, lookChromium); got != chromeBin {
		t.Fatalf("expected Chrome %q, got %q", chromeBin, got)
	}
}
